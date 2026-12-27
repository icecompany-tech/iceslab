package app

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// inventoryWorkerDB refuses to migrate a reused database, even on loopback.
func inventoryWorkerDB(t *testing.T, ctx context.Context) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("ICESLAB_ADDRESS_WORKER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh iceslab_address_worker_test database on loopback")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Port() == "" ||
		u.Path != "/iceslab_address_worker_test" || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" {
		t.Fatal("unsafe address worker test DSN")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Database != "iceslab_address_worker_test" {
		t.Fatal("invalid address worker test connection")
	}
	for _, alt := range cfg.ConnConfig.Fallbacks {
		if alt.Host != "127.0.0.1" {
			t.Fatal("non-local fallback")
		}
	}
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	var fresh bool
	if err := db.QueryRow(ctx, `SELECT current_database()='iceslab_address_worker_test' AND inet_server_addr()='127.0.0.1'::inet AND NOT EXISTS (
 SELECT FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname IN ('panel','public'))`).Scan(&fresh); err != nil || !fresh {
		t.Fatal("address worker requires a fresh dedicated database")
	}
	if err := schema.MigratePublic(ctx, dsn, os.DirFS(filepath.Join("..", "..", "db", "migrations"))); err != nil {
		t.Fatal(err)
	}
	if err := schema.Up(ctx, dsn); err != nil {
		t.Fatal(err)
	}
	return db
}

// Every write here goes through Work, including initial discovery and recovery.
// Only the agent is synthetic. Each poll gets a new worker and a fixed clock.
func TestScheduledAddressInventoryPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	db := inventoryWorkerDB(t, ctx)
	node := uuid.New()
	if _, err := db.Exec(ctx, `INSERT INTO nodes (id,name,address,status,heartbeat_secret,updated_at)
 VALUES ($1,'worker-node','192.0.2.42','online','synthetic',now())`, node); err != nil {
		t.Fatal(err)
	}
	store := addressinventory.New(db)
	start := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC)
	const initial = "1.1.1.1"
	const changed = "8.8.4.4"
	gen, restart := uuid.NewString(), uuid.NewString()
	source := uuid.NewString()
	snapshot := func(generation, rev, ip string, at time.Time) wire.AddressSnapshot {
		snap := wire.AddressSnapshot{Schema: 1, NodeID: node.String(), Generation: generation, Revision: rev, ObservedAt: at.Format(time.RFC3339Nano), Addresses: []wire.AddressObservation{}, Routes: []wire.AddressRoute{}}
		if ip != "" {
			snap.Addresses = append(snap.Addresses, wire.AddressObservation{ID: source, Interface: "eth0", LocalIP: "10.0.0.42", PrefixLength: 24, Up: true, Kind: "host", Observations: []wire.AddressProbe{{Observer: "a", PublicIP: ip, Status: "ok"}, {Observer: "b", PublicIP: ip, Status: "ok"}}})
		}
		return snap
	}
	read := func(at time.Time) addressinventory.Inventory {
		t.Helper()
		got, found, err := store.Read(ctx, node, at)
		if err != nil || !found || got.NodeID != node.String() || got.Addresses == nil {
			t.Fatalf("read: found %v, status %q, error %v", found, got.Status, err)
		}
		return got
	}
	checkIPs := func(at time.Time, want ...string) {
		t.Helper()
		ips, err := store.ConfirmedPublicIPs(ctx, at)
		if err != nil || !slices.Equal(ips, want) {
			t.Fatalf("confirmed IPs %v, want %v: %v", ips, want, err)
		}
	}
	poll := func(target *addressinventory.Store, at time.Time, snap wire.AddressSnapshot, replyErr error) error {
		var calls atomic.Int32
		w := addressInventoryWorker{store: target, clock: kernel.FixedClock(at), agent: addressAgentFunc(func(request context.Context, id uuid.UUID) (wire.AddressSnapshot, error) {
			deadline, bounded := request.Deadline()
			if !bounded || time.Until(deadline) > 5*time.Second || id != node {
				t.Error("unbounded or misdirected inventory poll")
			}
			calls.Add(1)
			return snap, replyErr
		})}
		err := w.Work(ctx, nil)
		if calls.Load() != 1 {
			t.Errorf("expected one agent request, got %d", calls.Load())
		}
		return err
	}
	run := func(at time.Time, snap wire.AddressSnapshot, replyErr error) addressinventory.Inventory {
		t.Helper()
		if err := poll(store, at, snap, replyErr); err != nil {
			t.Fatal(err)
		}
		return read(at)
	}
	empty := wire.AddressSnapshot{}
	first := snapshot(gen, "10", initial, start)
	if got := run(start, empty, context.DeadlineExceeded); got.Status != "unknown" || len(got.Addresses) != 0 {
		t.Fatal("timeout before discovery must leave inventory unknown")
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pollErr := poll(addressinventory.New(tx), start, first, nil)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if pollErr != nil {
		t.Fatal(pollErr)
	}
	if got := read(start); got.Status != "unknown" || len(got.Addresses) != 0 {
		t.Fatal("aborted transaction published a snapshot")
	}
	checkIPs(start)
	baseline := run(start, first, nil)
	if baseline.Status != "ready" || baseline.ObservedAt != first.ObservedAt || len(baseline.Addresses) != 1 || baseline.Addresses[0].State != "confirmed" || baseline.Addresses[0].PublicIP != initial {
		t.Fatal("retry did not commit the initial observation")
	}
	checkIPs(start, initial)

	later := start.Add(time.Second)
	for _, tc := range []struct {
		name string
		snap wire.AddressSnapshot
		err  error
	}{
		{"exact replay", first, nil},
		{"same revision different body", snapshot(gen, "10", changed, later), nil},
		{"lower revision", snapshot(gen, "9", changed, later), nil},
		{"clock regression", snapshot(gen, "11", changed, start.Add(-time.Second)), nil},
		{"future observation", snapshot(gen, "11", changed, later.Add(time.Second)), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := run(later, tc.snap, tc.err); !reflect.DeepEqual(got, baseline) {
				t.Error("failed or replayed observation changed stored evidence")
			}
			checkIPs(later, initial)
		})
	}
	assertStale := func(got addressinventory.Inventory, observedAt string) {
		t.Helper()
		if got.Status != "stale" || got.ObservedAt != observedAt || len(got.Addresses) != 1 ||
			got.Addresses[0].State != "unverified" || got.Addresses[0].PublicIP != initial {
			t.Fatal("poll failure did not retain stale evidence and invalidate confirmation")
		}
	}
	assertStale(run(later, empty, context.DeadlineExceeded), first.ObservedAt)
	checkIPs(later)
	if got := run(later, first, nil); !reflect.DeepEqual(got, baseline) {
		t.Fatal("identical unexpired snapshot did not recover from a transient timeout")
	}
	checkIPs(later, initial)
	assertStale(run(later, empty, &fleet.AgentError{Status: http.StatusServiceUnavailable}), first.ObservedAt)
	assertStale(run(later, first, nil), first.ObservedAt)
	checkIPs(later)
	fresh := snapshot(gen, "11", initial, later)
	if got := run(later, fresh, nil); got.Status != "ready" || got.ObservedAt != fresh.ObservedAt {
		t.Fatal("new revision did not recover inventory after 503")
	}
	checkIPs(later, initial)
	// The nested poll reserves a newer ticket while the first is still awaiting
	// the agent. Its timeout must invalidate the older in-flight success.
	var nestedErr error
	outer := addressInventoryWorker{store: store, clock: kernel.FixedClock(later), agent: addressAgentFunc(func(context.Context, uuid.UUID) (wire.AddressSnapshot, error) {
		nestedErr = poll(store, later, empty, context.DeadlineExceeded)
		return snapshot(gen, "12", changed, later), nil
	})}
	if err := outer.Work(ctx, nil); err != nil || nestedErr != nil {
		t.Fatalf("overlap: %v %v", err, nestedErr)
	}
	assertStale(read(later), fresh.ObservedAt)
	checkIPs(later)
	expiry := later.Add(addressinventory.MaxAge)
	if got := run(expiry, empty, context.DeadlineExceeded); got.Status != "stale" || got.ObservedAt != fresh.ObservedAt || len(got.Addresses) != 1 || got.Addresses[0].State != "unverified" {
		t.Fatal("timeout extended evidence past expiry")
	}
	checkIPs(expiry)
	if got := run(expiry, empty, fleet.ErrAgentUnsupported); got.Status != "unsupported" || len(got.Addresses) != 0 {
		t.Fatal("legacy 404 did not hide inventory")
	}
	checkIPs(expiry)
	if got := run(expiry, first, nil); got.Status != "unsupported" {
		t.Fatal("expired replay cleared unsupported status")
	}

	reboot := expiry.Add(time.Second)
	current := run(reboot, snapshot(restart, "1", changed, reboot), nil)
	if current.Status != "ready" || len(current.Addresses) != 1 || current.Addresses[0].State != "conflict" || current.Addresses[0].ExpectedIP != "" || current.Addresses[0].Reason != "observed_ip_changed" || current.Addresses[0].PublicIP != changed || current.Addresses[0].ID != source {
		t.Fatal("NAT change across restart lost identity or confirmed unexpected IP")
	}
	checkIPs(reboot)
	retry := reboot.Add(time.Second)
	if got := run(retry, snapshot(gen, "999", initial, retry), nil); !reflect.DeepEqual(got, current) {
		t.Fatal("retired generation resurrected its previous IP")
	}
	checkIPs(retry)
	restored := run(retry, snapshot(restart, "2", initial, retry), nil)
	if restored.Status != "ready" || len(restored.Addresses) != 1 || restored.Addresses[0].State != "confirmed" {
		t.Fatal("return to original NAT address not confirmed")
	}
	checkIPs(retry, initial)
	removed := retry.Add(time.Second)
	if got := run(removed, snapshot(restart, "3", "", removed), nil); got.Status != "ready" || got.ObservedAt != removed.Format(time.RFC3339Nano) || len(got.Addresses) != 0 {
		t.Fatal("empty replacement kept an obsolete address")
	}
	checkIPs(removed)
	var status string
	if err := db.QueryRow(ctx, "SELECT status FROM nodes WHERE id=$1", node).Scan(&status); err != nil || status != "online" {
		t.Fatal("inventory poll affected node health")
	}
}
