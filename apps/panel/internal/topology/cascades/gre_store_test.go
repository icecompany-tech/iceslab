package cascades

import (
	"errors"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
)

func TestGREAllocationRendersMirroredEnds(t *testing.T) {
	a := GREAllocation{
		LinkID: uuid.New(), From: uuid.New(), To: uuid.New(), FromOuter: "198.51.100.2", ToOuter: "198.51.100.3",
		Slot: 3, MTU: 1400, Revision: 17,
	}
	left, err := a.GREMaterials(a.From)
	if err != nil {
		t.Fatal(err)
	}
	right, err := a.GREMaterials(a.To)
	if err != nil {
		t.Fatal(err)
	}
	if left.LinkID != a.LinkID.String() || left.LinkID != right.LinkID || left.Revision != "17" ||
		left.Revision != right.Revision || left.Iface != "gre-l3" || left.Iface != right.Iface ||
		left.MTU != 1400 || left.MTU != right.MTU || left.LocalOuter != right.RemoteOuter ||
		right.LocalOuter != left.RemoteOuter || left.LocalInnerCIDR != right.RemoteInner+"/32" ||
		right.LocalInnerCIDR != left.RemoteInner+"/32" || left.RemoteInner == right.RemoteInner {
		t.Fatal("GRE ends are not mirrored")
	}
	if _, err := a.GREMaterials(uuid.New()); err == nil {
		t.Fatal("foreign node received GRE material")
	}
	a.Withdrawn = true
	if _, err := a.GREMaterials(a.From); err == nil {
		t.Fatal("withdrawn allocation could still be rendered")
	}
}

func newGREPostgresFixture(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("PANEL_GRE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a disposable PANEL_GRE_TEST_DATABASE_URL")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" ||
		u.Path != "/iceslab_gre_test" || u.RawQuery != "sslmode=disable" || u.Fragment != "" {
		t.Fatal("unsafe GRE fixture database")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1024 || port > 65535 {
		t.Fatal("invalid GRE fixture port")
	}
	ctx := t.Context()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open fixture pool")
	}
	t.Cleanup(db.Close)
	var empty bool
	if err := db.QueryRow(ctx, "SELECT current_database()='iceslab_gre_test' AND to_regclass('public.cascades') IS NULL AND to_regnamespace('panel') IS NULL").Scan(&empty); err != nil || !empty {
		t.Fatal("GRE fixture database must be empty")
	}
	for range 2 {
		if err := schema.Up(ctx, dsn); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(ctx, "CREATE TABLE public.cascades (id uuid PRIMARY KEY, name text NOT NULL, enabled boolean NOT NULL DEFAULT true, mode text NOT NULL DEFAULT 'chain', hide_hops_from_sub boolean NOT NULL DEFAULT true, auto_profile boolean NOT NULL DEFAULT false, entry_policy_id uuid, next_direction_tag integer NOT NULL DEFAULT 1, created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now())"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `
CREATE TABLE route_policies (id uuid PRIMARY KEY, name text, ordinal int, direct_domains text[], block_domains text[]);
CREATE TABLE nodes (id uuid PRIMARY KEY, policy_id uuid, address text NOT NULL DEFAULT '', status text NOT NULL DEFAULT 'online', deleted_at timestamptz);
CREATE TABLE node_policy_rules (policy_id uuid, enabled boolean, action_kind text);
CREATE TABLE group_route_policies (group_id uuid, policy_id uuid);
CREATE TABLE group_profiles (group_id uuid, profile_id uuid);
CREATE TABLE profiles (id uuid PRIMARY KEY, enabled boolean, protocol text);
CREATE TABLE profile_node_bindings (id uuid PRIMARY KEY, profile_id uuid, node_id uuid, enabled boolean);
CREATE TABLE hosts (id uuid PRIMARY KEY, binding_id uuid, enabled boolean);
CREATE TABLE group_hosts (group_id uuid, host_id uuid);
CREATE TABLE group_cascades_off (group_id uuid, cascade_id uuid);
CREATE TABLE group_cascade_exits (group_id uuid, cascade_id uuid, direction_id uuid, exit_node_id uuid);
CREATE TABLE group_members (group_id uuid, user_id uuid);
CREATE TABLE users (id uuid PRIMARY KEY, status text, expire_at timestamptz, deleted_at timestamptz);
`); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestGREAllocationLifecyclePostgres(t *testing.T) {
	db := newGREPostgresFixture(t)
	ctx := t.Context()
	ids := [2]uuid.UUID{uuid.New(), uuid.New()}
	versions := make(map[uuid.UUID]time.Time, len(ids))
	for _, id := range ids {
		var version time.Time
		if err := db.QueryRow(ctx, "INSERT INTO cascades (id, name) VALUES ($1, $2) RETURNING updated_at", id, id.String()).Scan(&version); err != nil {
			t.Fatal(err)
		}
		versions[id] = version
	}
	w := NewWriter(db, WriterDependencies{})
	intent := GREPairIntent{
		From: uuid.New(), To: uuid.New(), FromOuter: netip.MustParseAddr("198.51.100.2"),
		ToOuter: netip.MustParseAddr("198.51.100.3"), MTU: 1400,
	}
	type call struct {
		value GREAllocation
		err   error
	}
	start := make(chan struct{})
	done := make(chan call, 3)
	for _, id := range []uuid.UUID{ids[0], ids[1], ids[0]} {
		go func(id uuid.UUID) {
			<-start
			pair := intent
			if id == ids[1] {
				pair.ToOuter = netip.MustParseAddr("198.51.100.4")
			}
			rows, err := w.ReconcileGREMaterials(ctx, id, versions[id], nil, []GREPairIntent{pair})
			if err != nil || len(rows) != 1 {
				done <- call{err: errors.Join(err, errors.New("expected one GRE allocation"))}
				return
			}
			done <- call{value: rows[0]}
		}(id)
	}
	close(start)
	slots := make(map[int32]uuid.UUID)
	first := make(map[uuid.UUID]GREAllocation)
	for range 3 {
		got := <-done
		if got.err != nil {
			t.Fatal(got.err)
		}
		row := got.value
		if owner, exists := slots[row.Slot]; exists && owner != row.CascadeID {
			t.Fatal("parallel cascades share a slot")
		}
		if old, exists := first[row.CascadeID]; exists && old != row {
			t.Fatal("parallel retries changed an allocation")
		}
		slots[row.Slot], first[row.CascadeID] = row.CascadeID, row
	}
	initial := first[ids[0]]
	version := versions[ids[0]]
	if _, err := w.ReconcileGREMaterials(ctx, ids[0], version.Add(-time.Second), []GREAllocation{initial}, nil); !errors.Is(err, ErrGREMaterialChanged) {
		t.Fatalf("stale topology version accepted: %v", err)
	}
	reverse := GREPairIntent{From: uuid.New(), To: uuid.New(), FromOuter: intent.ToOuter, ToOuter: intent.FromOuter, MTU: intent.MTU}
	if _, err := w.ReconcileGREMaterials(ctx, ids[1], versions[ids[1]], []GREAllocation{first[ids[1]]}, []GREPairIntent{reverse}); err == nil {
		t.Fatal("active outer endpoints were reserved twice")
	}
	still, err := NewDBStore(db).GREAllocations(ctx, ids[1])
	if err != nil || len(still) != 1 || still[0] != first[ids[1]] {
		t.Fatalf("conflicting allocation did not roll back: %v", err)
	}
	checkGRECoordinatorPostgres(t, w, first[ids[1]])
	checkGRELegacyProofCleanupPostgres(t, w, first[ids[1]])
	applied, err := w.ReconcileGREMaterials(ctx, ids[0], version, []GREAllocation{initial}, nil)
	if err != nil || len(applied) != 1 || !applied[0].Withdrawn || applied[0].Revision != 2 {
		t.Fatalf("withdrawal failed: %v", err)
	}
	if _, err := w.ReconcileGREMaterials(ctx, ids[0], version, []GREAllocation{initial}, []GREPairIntent{intent}); !errors.Is(err, ErrGREMaterialChanged) {
		t.Fatalf("stale material resurrected: %v", err)
	}
	renewed, err := w.ReconcileGREMaterials(ctx, ids[0], version, applied, []GREPairIntent{intent})
	if err != nil || len(renewed) != 1 || renewed[0].Withdrawn ||
		renewed[0].Revision != 3 || renewed[0].LinkID != initial.LinkID || renewed[0].Slot != initial.Slot {
		t.Fatalf("explicit renewal failed: %v", err)
	}
	checkGREWorkerPostgres(t, w, renewed[0])
	state, err := NewDBStore(db).GREAllocations(ctx, ids[0])
	if err != nil || len(state) != 1 {
		t.Fatalf("read GRE withdrawal: %v", err)
	}
	mTLSAllocation, err := w.ReconcileGREMaterials(ctx, ids[0], version, state, []GREPairIntent{intent})
	if err != nil || len(mTLSAllocation) != 1 {
		t.Fatalf("allocate mTLS cleanup fixture: %v", err)
	}
	checkGREExpiredCleanupMTLS(t, w, mTLSAllocation[0])
	if err := beginCascadeTx(ctx, db, func(tx cascadeTx) error {
		store := NewDBStore(tx)
		if _, err := store.queries.LockCascade(ctx, ids[0]); err != nil {
			return err
		}
		if err := store.queries.WithdrawCascadeGRE(ctx, ids[0]); err != nil {
			return err
		}
		_, err := store.queries.DeleteCascade(ctx, ids[0])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	tombstone, err := NewDBStore(db).GREAllocations(ctx, ids[0])
	if err != nil || len(tombstone) != 1 || !tombstone[0].Withdrawn || tombstone[0].Revision != mTLSAllocation[0].Revision+2 {
		t.Fatalf("cascade delete lost its tombstone: %v", err)
	}
	if _, err := w.ReconcileGREMaterials(ctx, ids[0], version, tombstone, []GREPairIntent{intent}); !errors.Is(err, ErrNoRow) {
		t.Fatalf("deleted cascade was accepted: %v", err)
	}
}
