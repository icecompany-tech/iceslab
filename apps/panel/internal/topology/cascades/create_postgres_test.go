package cascades

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
)

type createSyncEffects struct {
	fail error
}

func (e *createSyncEffects) EnqueueInboundSync(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	if _, err := tx.Exec(ctx, "INSERT INTO pg_temp.create_sync_fixture(node_id) VALUES($1)", id); err != nil {
		return err
	}
	return e.fail
}

func TestCreateCascadeMaterialsPostgres(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set PANEL_TEST_DATABASE_URL to exercise PostgreSQL")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid test database configuration")
	}
	// Keep the fixture's private effect queue on the writer's connection.
	cfg.MaxConns = 1
	ctx := t.Context()
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("open test database")
	}
	defer db.Close()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	a, b, outbound := uuid.New(), uuid.New(), uuid.New()
	name := "create-" + uuid.NewString()
	defer func() {
		clean, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, stmt := range []struct {
			sql  string
			args []any
		}{
			{"DELETE FROM cascades WHERE name=ANY($1::text[])", []any{[]string{name, name + "-named", name + "-legacy", name + "-other"}}},
			{"DELETE FROM named_outbounds WHERE id=$1", []any{outbound}},
			{"DELETE FROM nodes WHERE id=ANY($1::uuid[])", []any{[]uuid.UUID{a, b}}},
		} {
			if _, err := db.Exec(clean, stmt.sql, stmt.args...); err != nil {
				t.Errorf("clean fixture: %v", err)
			}
		}
	}()
	exec("CREATE TEMP TABLE create_sync_fixture (node_id uuid NOT NULL)")
	for _, node := range []uuid.UUID{a, b} {
		exec("INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at) VALUES($1,$2,$3,'fixture',now())", node, node.String(), node.String()+".test")
	}
	exec("INSERT INTO named_outbounds(id,name,type,config,updated_at) VALUES($1,$2,'socks',$3,now())",
		outbound, outbound.String(), []byte(`{"server":"exit.test","port":1080}`))
	count := func(want int, sql string, args ...any) {
		t.Helper()
		var got int
		if err := db.QueryRow(ctx, sql, args...).Scan(&got); err != nil || got != want {
			t.Fatalf("expected %d rows, got %d: %v", want, got, err)
		}
	}

	entry, cell, awg := "xray", "vless", "awg"
	copyID := uuid.New()
	in := input.Create{Name: name, Mode: "chain", Enabled: true,
		Positions:  []input.Position{{NodeIDs: []uuid.UUID{a}, EntryProtocol: &entry, LinkProtocol: &cell, LinkParams: &input.LinkParams{Underlay: &awg}}},
		Directions: []input.Direction{{ID: &copyID, NodeIDs: []uuid.UUID{b}}},
	}
	injected := errors.New("fixture enqueue failure")
	effects := &createSyncEffects{fail: injected}
	w := NewWriter(db, WriterDependencies{Effects: effects})
	if id, err := w.Create(ctx, in); !errors.Is(err, injected) || id != uuid.Nil {
		t.Fatalf("expected atomic refusal on enqueue, got %v", err)
	}
	count(0, "SELECT count(*) FROM cascades WHERE name=$1", name)
	count(0, "SELECT count(*) FROM cascade_hops WHERE node_id=$1", a)
	count(0, "SELECT count(*) FROM cascade_position_nodes WHERE node_id=$1", a)
	count(0, "SELECT count(*) FROM cascade_direction_nodes WHERE node_id=$1", b)
	count(0, "SELECT count(*) FROM cascade_links WHERE from_node_id=$1", a)
	count(0, "SELECT count(*) FROM cascade_tunnels WHERE from_node_id=$1", a)
	count(0, "SELECT count(*) FROM pg_temp.create_sync_fixture")
	effects.fail = nil
	id, err := w.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	count(1, "SELECT count(*) FROM cascade_directions d JOIN cascade_links l ON (l.cascade_id,l.direction_tag)=(d.cascade_id,d.tag) WHERE d.cascade_id=$1 AND d.id<>$2 AND d.link_port=l.port AND l.to_node_id=$3 AND l.config->>'uuid' IS NOT NULL", id, copyID, b)
	count(1, "SELECT count(*) FROM cascades WHERE id=$1 AND next_direction_tag=2", id)
	count(1, "SELECT count(*) FROM cascade_hops WHERE cascade_id=$1 AND node_id=$2 AND link_config->>'uuid' IS NOT NULL", id, a)
	count(1, "SELECT count(*) FROM cascade_hops WHERE cascade_id=$1 AND node_id=$2 AND link_config IS NULL", id, b)
	count(1, "SELECT count(*) FROM cascade_tunnels WHERE cascade_id=$1 AND port=27000+index AND config->'from'->>'publicKey' IS NOT NULL", id)
	count(2, "SELECT count(*) FROM pg_temp.create_sync_fixture")
	count(2, "SELECT count(DISTINCT node_id) FROM pg_temp.create_sync_fixture")

	// Compare digests, keeping issued material out of test logs.
	digest := func() []string {
		t.Helper()
		var result []string
		err := db.QueryRow(ctx, "SELECT ARRAY[(SELECT md5(config::text) FROM cascade_links WHERE cascade_id=$1),(SELECT md5(config::text) FROM cascade_tunnels WHERE cascade_id=$1),(SELECT md5(link_config::text) FROM cascade_hops WHERE cascade_id=$1 AND node_id=$2)]", id, a).Scan(&result)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	before := digest()
	disabled := in
	disabled.Enabled = false
	var conflict *pgconn.PgError
	if duplicate, err := w.Create(ctx, disabled); duplicate != uuid.Nil || !errors.As(err, &conflict) || conflict.ConstraintName != "cascades_name_key" {
		t.Fatalf("duplicate did not report a name conflict: %v", err)
	}
	if !slices.Equal(before, digest()) {
		t.Fatal("duplicate creation rotated material")
	}
	count(2, "SELECT count(*) FROM pg_temp.create_sync_fixture")

	var kept uuid.UUID
	if err := db.QueryRow(ctx, "SELECT id FROM cascade_tunnels WHERE cascade_id=$1", id).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	bad := NewWriter(db, WriterDependencies{Effects: effects, Materials: foreignTunnelIssuer{kept}})
	other := disabled
	other.Name = name + "-other"
	if otherID, err := bad.Create(ctx, other); otherID != uuid.Nil || !errors.Is(err, ErrInvalidWrite) {
		t.Fatalf("expected foreign tunnel refusal, got %v", err)
	}
	count(1, "SELECT count(*) FROM cascade_tunnels WHERE cascade_id=$1 AND id=$2", id, kept)
	count(0, "SELECT count(*) FROM cascades WHERE name=$1", other.Name)
	count(2, "SELECT count(*) FROM pg_temp.create_sync_fixture")

	named := disabled
	named.Name = name + "-named"
	named.Directions = []input.Direction{{OutboundID: &outbound, LinkProtocol: &cell, LinkParams: in.Positions[0].LinkParams}}
	namedID, err := w.Create(ctx, named)
	if err != nil {
		t.Fatal(err)
	}
	count(1, "SELECT count(*) FROM cascade_directions WHERE cascade_id=$1 AND outbound_id=$2 AND link_port IS NULL AND link_protocol IS NULL AND link_params IS NULL", namedID, outbound)
	count(0, "SELECT count(*) FROM cascade_hops WHERE cascade_id=$1", namedID)
	count(0, "SELECT count(*) FROM cascade_links WHERE cascade_id=$1", namedID)
	count(0, "SELECT count(*) FROM cascade_tunnels WHERE cascade_id=$1", namedID)

	legacy := input.Create{Name: name + "-legacy", Mode: "balancer", Hops: []input.Hop{
		{NodeID: a, Position: 0, EntryProtocol: &entry, LinkProtocol: &cell}, {NodeID: b, Position: 1},
	}}
	legacyID, err := w.Create(ctx, legacy)
	if err != nil {
		t.Fatal(err)
	}
	count(1, "SELECT count(*) FROM cascade_hops WHERE cascade_id=$1 AND node_id=$2 AND link_config->>'uuid' IS NOT NULL", legacyID, b)
	count(1, "SELECT count(*) FROM cascade_hops WHERE cascade_id=$1 AND node_id=$2 AND link_config IS NULL", legacyID, a)
	count(0, "SELECT count(*) FROM cascade_links WHERE cascade_id=$1", legacyID)

	// Removing the last direction must not return its tag to the allocator.
	// An old client may still carry the previous route tag.
	var original uuid.UUID
	if err := db.QueryRow(ctx, "SELECT id FROM cascade_directions WHERE cascade_id=$1 AND tag=1", namedID).Scan(&original); err != nil {
		t.Fatal(err)
	}
	fixed := input.Direction{ID: &original, OutboundID: &outbound}
	region := func(code string) input.Direction { return input.Direction{NodeIDs: []uuid.UUID{b}, CountryCode: &code} }
	change := func(dirs ...input.Direction) input.Update {
		return input.Update{Create: input.Create{Positions: in.Positions, Directions: dirs}, PositionsSet: true, DirectionsSet: true}
	}
	edit := func(dirs ...input.Direction) error {
		return w.UpdateFields(ctx, namedID, change(dirs...))
	}
	verify := func(next int) {
		t.Helper()
		count(1, "SELECT count(*) FROM cascades WHERE id=$1 AND next_direction_tag=$2", namedID, next)
		count(1, "SELECT count(*) FROM cascade_directions WHERE id=$1 AND cascade_id=$2 AND tag=1 AND outbound_id=$3", original, namedID, outbound)
	}
	if err := edit(fixed, region("NL")); err != nil {
		t.Fatal(err)
	}
	verify(3)
	count(1, "SELECT count(*) FROM cascade_directions WHERE cascade_id=$1 AND country_code='NL' AND tag=2", namedID)
	if err := edit(fixed); err != nil {
		t.Fatal(err)
	}
	count(0, "SELECT count(*) FROM cascade_directions WHERE cascade_id=$1 AND tag=2", namedID)
	if err := edit(region("SE"), fixed); err != nil {
		t.Fatal(err)
	}
	count(0, "SELECT count(*) FROM cascade_directions WHERE cascade_id=$1 AND tag=2", namedID)
	count(1, "SELECT count(*) FROM cascade_directions WHERE cascade_id=$1 AND country_code='SE' AND tag=3", namedID)
	verify(4)
	tunnelProof := func() string {
		t.Helper()
		var proof string
		if err := db.QueryRow(ctx, "SELECT md5(row(id,from_node_id,to_node_id,index,port,config)::text) FROM cascade_tunnels WHERE cascade_id=$1", namedID).Scan(&proof); err != nil {
			t.Fatal("read surviving tunnel")
		}
		return proof
	}
	previous := tunnelProof()
	exec("UPDATE cascades SET next_direction_tag=255 WHERE id=$1", namedID)
	queue := func() []string {
		t.Helper()
		var nodes []string
		if err := db.QueryRow(ctx, "SELECT ARRAY(SELECT node_id::text FROM pg_temp.create_sync_fixture ORDER BY node_id)").Scan(&nodes); err != nil {
			t.Fatal("read test sync queue")
		}
		return nodes
	}
	pending := queue()
	assertUnchanged := func() {
		t.Helper()
		verify(255)
		if !slices.Equal(pending, queue()) {
			t.Fatal("failed edit changed sync queue")
		}
		count(1, "SELECT count(*) FROM cascade_directions WHERE cascade_id=$1 AND country_code='SE' AND tag=3", namedID)
		count(1, "SELECT count(*) FROM cascade_tunnels WHERE cascade_id=$1 AND id=$2", id, kept)
		if tunnelProof() != previous || !slices.Equal(before, digest()) {
			t.Fatal("failed edit changed tunnel material")
		}
	}
	if err := bad.UpdateFields(ctx, namedID, change(fixed)); !errors.Is(err, ErrInvalidWrite) {
		t.Fatal("foreign tunnel deletion not rejected")
	}
	assertUnchanged()
	effects.fail = injected
	err = edit(fixed, region("DE"))
	effects.fail = nil
	if !errors.Is(err, injected) {
		t.Fatal("expected enqueue failure during update")
	}
	assertUnchanged()
	if err := edit(fixed, region("DE")); err != nil {
		t.Fatal(err)
	}
	verify(256)
	count(1, "SELECT count(*) FROM cascade_directions WHERE cascade_id=$1 AND country_code='DE' AND tag=255", namedID)
	if tunnelProof() != previous {
		t.Fatal("rotated an unchanged physical tunnel")
	}
	if err := edit(fixed); err != nil {
		t.Fatal(err)
	}
	verify(256)
	count(0, "SELECT count(*) FROM cascade_tunnels WHERE cascade_id=$1", namedID)
	var exhausted *invalidCreateInput
	if err := edit(fixed, region("CH")); !errors.As(err, &exhausted) || exhausted.Error() != "direction tag range exhausted" {
		t.Fatal("expected explicit tag exhaustion")
	}
	verify(256)
	count(1, "SELECT count(*) FROM cascade_directions WHERE cascade_id=$1", namedID)
}

type foreignTunnelIssuer struct{ foreign uuid.UUID }

func (i foreignTunnelIssuer) Issue(ctx context.Context, tx pgx.Tx, req TopologyMaterialRequest) (TopologyMaterials, error) {
	result, err := (StoredMaterialIssuer{}).Issue(ctx, tx, req)
	result.DroppedTunnelIDs = []uuid.UUID{i.foreign}
	return result, err
}
