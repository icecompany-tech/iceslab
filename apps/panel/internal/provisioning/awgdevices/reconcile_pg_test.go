package awgdevices_test

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

const reconcileTestDatabase = "iceslab_awg_devices_test"

func TestAWGReconcilePostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	pool, dsn := openAWGReconcilePostgres(t, ctx)
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS("../../../db/migrations"), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("bootstrap fresh AWG stand: %v", err)
	}

	fx := seedAWGReconcileFixture(t, ctx, pool)
	store := awgdevices.NewStore(pool)
	agent := &reconcileAgent{}
	target := awgdevices.Target{NodeID: fx.node, BindingID: fx.binding}

	a := reserveReconcileDevice(t, ctx, store, fx.userA, fx.profile, 1, "10.66.66.2")
	forceAWGDue(t, ctx, pool, fx.binding)
	if err := store.ReconcileDue(ctx, agent); err != nil {
		t.Fatalf("ungranted reservation triggered reconciliation: %v", err)
	}
	if got := agent.count(); got != 0 {
		t.Fatalf("reservation without access caused %d agent calls", got)
	}

	grantAWGProfile(t, ctx, pool, fx.group, fx.profile)
	confirmAWGDevice(t, ctx, store, agent, target, a)
	if got := agent.count(); got != 1 || len(agent.last().Devices) != 1 {
		t.Fatalf("first confirmed delivery calls=%d devices=%d", got, len(agent.last().Devices))
	}
	agent.clear()
	forceAWGDue(t, ctx, pool, fx.binding)
	if !errors.Is(store.EnableDeviceLeases(ctx, target, fx.profile, false, leaseTestProbe), awgdevices.ErrConflict) || !errors.Is(store.VerifyDeviceLeases(ctx, target, fx.profile, false, leaseTestProbe), awgdevices.ErrConflict) {
		t.Fatal("v2 binding was enrolled into v3")
	}
	// A non-versioned worker must not be able to postpone the claim and
	// leave a stale delivery active by reading its old projection.
	_, legacyErr := pool.Exec(ctx, `UPDATE panel.awg_deliveries
		SET next_check_at=clock_timestamp()+interval '20 seconds'
		WHERE owner_id=$1 AND binding_id=$2 AND next_check_at <= now()`, fx.userA, fx.binding)
	var rejected *pgconn.PgError
	if !errors.As(legacyErr, &rejected) || rejected.Code != "55000" {
		t.Fatal("legacy worker claimed a versioned AWG delivery")
	}
	if err := store.ReconcileDue(ctx, agent); err != nil {
		t.Fatalf("unchanged active delivery sweep: %v", err)
	}
	if got := agent.count(); got != 0 {
		t.Fatalf("unchanged active delivery was resent %d times", got)
	}

	// F is a normal, valid reservation but is deliberately left unconfirmed.
	// Repeating A must send only A; explicitly confirming C may then send A+C,
	// but never the pending F.
	f := reserveReconcileDevice(t, ctx, store, fx.userA, fx.profile, 6, "10.66.66.7")
	agent.clear()
	confirmAWGDevice(t, ctx, store, agent, target, a)
	if got := agent.last().Devices; len(got) != 1 || !hasAWGDevice(got, a.DeviceID) || hasAWGDevice(got, f.DeviceID) {
		t.Fatal("repeated confirmation of A included the pending F")
	}

	c := reserveReconcileDevice(t, ctx, store, fx.userA, fx.profile, 3, "10.66.66.4")
	confirmAWGDevice(t, ctx, store, agent, target, c)
	if got := agent.last().Devices; len(got) != 2 || !hasAWGDevice(got, a.DeviceID) || !hasAWGDevice(got, c.DeviceID) || hasAWGDevice(got, f.DeviceID) {
		t.Fatal("explicit confirmation did not publish both confirmed devices")
	}
	agent.clear()
	if _, err := store.Revoke(ctx, f.Identity, f.Revision); err != nil {
		t.Fatalf("revoke pending F: %v", err)
	}
	forceAWGDue(t, ctx, pool, fx.binding)
	if err := store.ReconcileDue(ctx, agent); err != nil || agent.count() != 0 {
		t.Fatalf("pending F revoke changed active delivery: err=%v calls=%d", err, agent.count())
	}

	// A server-key reservation is also never background-published and can be
	// revoked without changing the already active A+C delivery.
	b := reserveReconcileDeviceWithKey(t, ctx, store, fx.userA, fx.profile, 2, "10.66.66.3", fx.serverKey)
	forceAWGDue(t, ctx, pool, fx.binding)
	if err := store.ReconcileDue(ctx, agent); err != nil || agent.count() != 0 {
		t.Fatalf("unconfirmed server-key sweep changed delivery: err=%v calls=%d", err, agent.count())
	}
	if _, err := store.Revoke(ctx, b.Identity, b.Revision); err != nil {
		t.Fatalf("revoke unconfirmed server-key reservation: %v", err)
	}
	forceAWGDue(t, ctx, pool, fx.binding)
	if err := store.ReconcileDue(ctx, agent); err != nil || agent.count() != 0 {
		t.Fatalf("unconfirmed server-key revoke changed delivery: err=%v calls=%d", err, agent.count())
	}

	// Confirm both devices, then revoke only the first. The sweep must reduce to
	// the surviving confirmed device and must not add an unconfirmed reservation.
	agent.clear()
	if _, err := store.Revoke(ctx, a.Identity, a.Revision); err != nil {
		t.Fatalf("revoke first confirmed device: %v", err)
	}
	forceAWGDue(t, ctx, pool, fx.binding)
	if err := store.ReconcileDue(ctx, agent); err != nil {
		t.Fatalf("reduce after one revoke: %v", err)
	}
	if got := agent.last().Devices; len(got) != 1 || !hasAWGDevice(got, c.DeviceID) || hasAWGDevice(got, a.DeviceID) {
		t.Fatal("revoke did not preserve only the surviving device")
	}

	d := reserveReconcileDevice(t, ctx, store, fx.userA, fx.profile, 4, "10.66.66.5")
	confirmAWGDevice(t, ctx, store, agent, target, d)
	if got := agent.last().Devices; len(got) != 2 || !hasAWGDevice(got, c.DeviceID) || !hasAWGDevice(got, d.DeviceID) {
		t.Fatal("explicit confirmation did not publish C+D")
	}

	// Remove access while the reduced snapshot is in flight. The post-ACK
	// recheck must fence the delivery and finish with an empty set. The hook is
	// deliberately reached with the remaining C, not with an empty withdrawal.
	agent.clear()
	var sawReduction bool
	agent.hook = func(cmd wire.AWGDeviceSnapshot) error {
		if len(cmd.Devices) == 1 && hasAWGDevice(cmd.Devices, c.DeviceID) {
			sawReduction = true
			denyAWGProfile(t, ctx, pool, fx.group, fx.profile)
		}
		return nil
	}
	if _, err := store.Revoke(ctx, d.Identity, d.Revision); err != nil {
		t.Fatalf("revoke D before access-removal race: %v", err)
	}
	forceAWGDue(t, ctx, pool, fx.binding)
	if err := store.ReconcileDue(ctx, agent); err == nil {
		t.Fatal("access removal during ACK was silently accepted")
	}
	if !sawReduction {
		t.Fatal("access removal hook did not observe the remaining C")
	}
	if calls := agent.snapshots(); len(calls) < 2 || len(calls[0].Devices) != 1 || !hasAWGDevice(calls[0].Devices, c.DeviceID) {
		t.Fatal("post-ACK reduction did not precede withdrawal")
	}
	if got := agent.last().Devices; len(got) != 0 {
		t.Fatal("access removal did not finish with empty snapshot")
	}
	assertAWGDeliveryPhase(t, ctx, pool, fx.binding, fx.userA, "withdrawn")

	// Re-granting alone cannot revive a withdrawn delivery or publish a new
	// reservation. Keep two active reservations and verify that a full denial
	// followed by another grant still requires ConfirmDevice.
	grantAWGProfile(t, ctx, pool, fx.group, fx.profile)
	g := reserveReconcileDevice(t, ctx, store, fx.userA, fx.profile, 7, "10.66.66.8")
	agent.clear()
	forceAWGDue(t, ctx, pool, fx.binding)
	if err := store.ReconcileDue(ctx, agent); err != nil {
		t.Fatalf("sweep after grant without confirmation: %v", err)
	}
	if got := agent.count(); got != 0 {
		t.Fatalf("grant without ConfirmDevice caused %d agent calls", got)
	}
	assertAWGDeliveryPhase(t, ctx, pool, fx.binding, fx.userA, "withdrawn")
	confirmAWGDevice(t, ctx, store, agent, target, c)
	if got := agent.last().Devices; len(got) != 1 || !hasAWGDevice(got, c.DeviceID) || hasAWGDevice(got, g.DeviceID) {
		t.Fatal("first confirmation after full withdrawal included G")
	}
	confirmAWGDevice(t, ctx, store, agent, target, g)
	if got := agent.last().Devices; len(got) != 2 || !hasAWGDevice(got, c.DeviceID) || !hasAWGDevice(got, g.DeviceID) {
		t.Fatal("second confirmation did not publish C+G")
	}
	denyAWGProfile(t, ctx, pool, fx.group, fx.profile)
	agent.clear()
	forceAWGDue(t, ctx, pool, fx.binding)
	if err := store.ReconcileDue(ctx, agent); err != nil || agent.count() != 1 || len(agent.last().Devices) != 0 {
		t.Fatalf("full denial of two active reservations: err=%v calls=%d", err, agent.count())
	}
	assertAWGDeliveryPhase(t, ctx, pool, fx.binding, fx.userA, "withdrawn")
	grantAWGProfile(t, ctx, pool, fx.group, fx.profile)
	agent.clear()
	forceAWGDue(t, ctx, pool, fx.binding)
	if err := store.ReconcileDue(ctx, agent); err != nil || agent.count() != 0 {
		t.Fatalf("repeat grant revived two active reservations without confirmation: err=%v calls=%d", err, agent.count())
	}
	assertAWGDeliveryPhase(t, ctx, pool, fx.binding, fx.userA, "withdrawn")

	// Explicitly restore one delivery, then simulate a stale/timeout ACK after
	// a worker restart. The failed row remains retryable and a fresh Store can
	// complete the empty withdrawal exactly once.
	agent.clear()
	confirmAWGDevice(t, ctx, store, agent, target, c)
	if got := agent.last().Devices; len(got) != 1 || !hasAWGDevice(got, c.DeviceID) || hasAWGDevice(got, g.DeviceID) {
		t.Fatal("post-regrant confirmation of C included G")
	}
	forceAWGApplyingDue(t, ctx, pool, fx.binding, fx.userA)
	agent.clear()
	agent.err = errors.Join(context.DeadlineExceeded, errAWGStale)
	if err := store.ReconcileDue(ctx, agent); err == nil || !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, errAWGStale) {
		t.Fatalf("timeout/stale ACK was not surfaced: %v", err)
	}
	assertAWGDeliveryPhase(t, ctx, pool, fx.binding, fx.userA, "withdrawing")
	agent.err = nil
	restarted := awgdevices.NewStore(pool)
	forceAWGDue(t, ctx, pool, fx.binding)
	if err := restarted.ReconcileDue(ctx, agent); err != nil {
		t.Fatalf("retry after worker restart: %v", err)
	}
	assertAWGDeliveryPhase(t, ctx, pool, fx.binding, fx.userA, "withdrawn")

	// Seed a second owner and leave both deliveries in an abandoned applying
	// state. Two workers with one blocking agent must claim distinct rows.
	grantAWGProfile(t, ctx, pool, fx.group, fx.profile)
	e := reserveReconcileDevice(t, ctx, store, fx.userB, fx.profile, 5, "10.66.66.6")
	confirmAWGDevice(t, ctx, store, agent, awgdevices.Target{NodeID: fx.node, BindingID: fx.binding}, e)
	forceAWGApplyingDue(t, ctx, pool, fx.binding, fx.userA)
	forceAWGApplyingDue(t, ctx, pool, fx.binding, fx.userB)
	agent.clear()
	agent.block = make(chan struct{})
	agent.entered = make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- awgdevices.NewStore(pool).ReconcileDue(ctx, agent) }()
	}
	select {
	case <-agent.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("concurrent workers did not enter the blocking agent")
	}
	waitForAWGCalls(t, agent, 2)
	close(agent.block)
	for range 2 {
		if err := <-results; err != nil {
			t.Fatalf("concurrent due worker: %v", err)
		}
	}
	calls := agent.snapshots()
	if len(calls) != 2 || calls[0].UserID == calls[1].UserID {
		t.Fatal("concurrent workers duplicated a delivery")
	}
	testAWGReconcileBudget(t, pool, fx, e)
	t.Run("ack_fence", func(t *testing.T) { testAWGAckFence(t, pool, fx, e) })
}

var errAWGStale = errors.New("stale AWG ACK")

type awgReconcileFixture struct {
	userA, userB, node, group, profile, binding uuid.UUID
	serverKey                                   string
}

func seedAWGReconcileFixture(t *testing.T, ctx context.Context, pool *pgxpool.Pool) awgReconcileFixture {
	t.Helper()
	fx := awgReconcileFixture{userA: uuid.New(), userB: uuid.New(), node: uuid.New(), group: uuid.New(), profile: uuid.New(), binding: uuid.New()}
	serverKeyBytes := reconcileKey(200)
	serverKey := base64.StdEncoding.EncodeToString(serverKeyBytes[:])
	cfg := `{"serverPublicKey":"` + serverKey + `","subnet":"10.66.66.0/24","obfuscation":{"jc":4,"jmin":40,"jmax":70,"s1":72,"s2":56,"s3":32,"s4":16,"h1":100,"h2":200,"h3":300,"h4":400}}`
	execAWGFixture(t, ctx, pool, `INSERT INTO users(id,short_id,username,subscription_token,status,enabled_protocols,
		hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at)
		VALUES($1,$2,$3,$4,'active','["amneziawg"]','fixture','','','fixture',$1,now()),
		      ($5,$6,$7,$8,'active','["amneziawg"]','fixture','','','fixture',$5,now())`,
		fx.userA, fx.userA.String()[:8], "awg-reconcile-a", "fixture-a", fx.userB, fx.userB.String()[:8], "awg-reconcile-b", "fixture-b")
	execAWGFixture(t, ctx, pool, `INSERT INTO nodes(id,name,address,status,heartbeat_secret,last_inbound_sync_at,updated_at)
		VALUES($1,'awg-reconcile-node','192.0.2.14','online','fixture',now(),now())`, fx.node)
	execAWGFixture(t, ctx, pool, `INSERT INTO groups(id,name,updated_at) VALUES($1,'awg-reconcile-group',now())`, fx.group)
	execAWGFixture(t, ctx, pool, `INSERT INTO profiles(id,name,protocol,config) VALUES($1,'AWG1','amneziawg',$2::jsonb)`, fx.profile, cfg)
	execAWGFixture(t, ctx, pool, `INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport)
		VALUES($1,$2,$3,51820,'udp')`, fx.binding, fx.profile, fx.node)
	execAWGFixture(t, ctx, pool, `INSERT INTO hosts(id,binding_id,remark,updated_at) VALUES($1,$2,'AWG1',now())`, uuid.New(), fx.binding)
	execAWGFixture(t, ctx, pool, `INSERT INTO group_members(group_id,user_id) VALUES($1,$2),($1,$3)`, fx.group, fx.userA, fx.userB)
	return awgReconcileFixture{userA: fx.userA, userB: fx.userB, node: fx.node, group: fx.group, profile: fx.profile, binding: fx.binding, serverKey: serverKey}
}

type reconcileAgent struct {
	mu      sync.Mutex
	calls   []wire.AWGDeviceSnapshot
	err     error
	hook    func(wire.AWGDeviceSnapshot) error
	block   chan struct{}
	entered chan struct{}
	once    sync.Once
}

func (a *reconcileAgent) ReconcileAWGDevices(_ context.Context, _ uuid.UUID, cmd wire.AWGDeviceSnapshot) error {
	copyCmd := cmd
	copyCmd.Devices = slices.Clone(cmd.Devices)
	a.mu.Lock()
	a.calls = append(a.calls, copyCmd)
	block, entered, hook, err := a.block, a.entered, a.hook, a.err
	a.mu.Unlock()
	if entered != nil {
		a.once.Do(func() { close(entered) })
	}
	if block != nil {
		<-block
	}
	if hook != nil {
		return hook(cmd)
	}
	return err
}

func (a *reconcileAgent) clear() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = nil
	a.err = nil
	a.hook = nil
	a.block = nil
	a.entered = nil
	a.once = sync.Once{}
}

func (a *reconcileAgent) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.calls)
}

func (a *reconcileAgent) last() wire.AWGDeviceSnapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.calls) == 0 {
		return wire.AWGDeviceSnapshot{}
	}
	return a.calls[len(a.calls)-1]
}

func (a *reconcileAgent) snapshots() []wire.AWGDeviceSnapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.calls)
}

func reserveReconcileDevice(t *testing.T, ctx context.Context, store *awgdevices.Store, owner, profile uuid.UUID, n byte, ip string) awgdevices.Device {
	keyBytes := reconcileKey(n)
	return reserveReconcileDeviceWithKey(t, ctx, store, owner, profile, n, ip, base64.StdEncoding.EncodeToString(keyBytes[:]))
}

func reserveReconcileDeviceWithKey(t *testing.T, ctx context.Context, store *awgdevices.Store, owner, profile uuid.UUID, n byte, ip, key string) awgdevices.Device {
	t.Helper()
	device, err := store.Reserve(ctx, awgdevices.Reservation{
		Identity:  awgdevices.Identity{DeviceID: uuid.NewSHA1(profile, []byte{n}), OwnerID: owner, ProfileID: profile},
		PublicKey: key, PeerIP: netip.MustParseAddr(ip),
	})
	if err != nil {
		t.Fatalf("reserve AWG fixture device: %v", err)
	}
	return device
}

func reconcileKey(n byte) [32]byte {
	var key [32]byte
	key[0], key[1], key[2], key[31] = 2, n, 42, 23
	return key
}

func confirmAWGDevice(t *testing.T, ctx context.Context, store *awgdevices.Store, agent *reconcileAgent, target awgdevices.Target, device awgdevices.Device) {
	t.Helper()
	got, err := store.ConfirmDevice(ctx, agent, target, device.Identity)
	if err != nil || got != device {
		t.Fatal("AWG fixture confirmation failed or returned an unexpected device")
	}
}

func hasAWGDevice(devices []wire.AWGDevice, id uuid.UUID) bool {
	for _, device := range devices {
		if device.DeviceID == id.String() {
			return true
		}
	}
	return false
}

func grantAWGProfile(t *testing.T, ctx context.Context, pool *pgxpool.Pool, group, profile uuid.UUID) {
	t.Helper()
	execAWGFixture(t, ctx, pool, `INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2) ON CONFLICT DO NOTHING`, group, profile)
}

func denyAWGProfile(t *testing.T, ctx context.Context, pool *pgxpool.Pool, group, profile uuid.UUID) {
	t.Helper()
	execAWGFixture(t, ctx, pool, `DELETE FROM group_profiles WHERE group_id=$1 AND profile_id=$2`, group, profile)
}

func forceAWGDue(t *testing.T, ctx context.Context, pool *pgxpool.Pool, binding uuid.UUID) {
	t.Helper()
	execAWGFixture(t, ctx, pool, `UPDATE panel.awg_deliveries SET next_check_at='epoch' WHERE binding_id=$1`, binding)
}

func forceAWGApplyingDue(t *testing.T, ctx context.Context, pool *pgxpool.Pool, binding, owner uuid.UUID) {
	t.Helper()
	execAWGFixture(t, ctx, pool, `WITH marker AS MATERIALIZED (SELECT set_config('iceslab.awg_owner_writer','v1',true))
        UPDATE panel.awg_deliveries SET phase='applying',touched_at=now()-interval '3 minutes',next_check_at='epoch' FROM marker WHERE binding_id=$1 AND owner_id=$2`, binding, owner)
}

func assertAWGDeliveryPhase(t *testing.T, ctx context.Context, pool *pgxpool.Pool, binding, owner uuid.UUID, want string) {
	t.Helper()
	var got string
	if err := pool.QueryRow(ctx, `SELECT phase FROM panel.awg_deliveries WHERE binding_id=$1 AND owner_id=$2`, binding, owner).Scan(&got); err != nil || got != want {
		t.Fatalf("AWG delivery phase=%q err=%v want %q", got, err, want)
	}
}

func waitForAWGCalls(t *testing.T, agent *reconcileAgent, want int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if agent.count() >= want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("agent calls=%d want at least %d", agent.count(), want)
}

func execAWGFixture(t *testing.T, ctx context.Context, pool *pgxpool.Pool, query string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(ctx, query, args...); err != nil {
		t.Fatalf("AWG fixture SQL: %v", err)
	}
}

func openAWGReconcilePostgres(t *testing.T, ctx context.Context) (*pgxpool.Pool, string) {
	t.Helper()
	dsn := os.Getenv("ICESLAB_AWG_DEVICES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh dedicated loopback PostgreSQL 16 database")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Port() == "" ||
		u.Path != "/"+reconcileTestDatabase || u.RawQuery != "sslmode=disable" || u.Fragment != "" {
		t.Fatal("requires the dedicated loopback AWG database with sslmode=disable")
	}
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid AWG reconciliation database configuration")
	}
	config.MaxConns = 8
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal("open AWG reconciliation database")
	}
	t.Cleanup(pool.Close)
	var fresh bool
	err = pool.QueryRow(ctx, `SELECT current_database()=$1
		AND inet_server_addr()='127.0.0.1'::inet
		AND current_setting('server_version_num')::int BETWEEN 160000 AND 169999
		AND to_regclass('public.users') IS NULL
		AND to_regnamespace('panel') IS NULL`, reconcileTestDatabase).Scan(&fresh)
	if err != nil || !fresh {
		t.Fatal("refusing an unexpected or non-fresh AWG reconciliation database")
	}
	return pool, dsn
}
