package parity_test

import (
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	provisioning "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	tags "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/geosets"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
	geoview "github.com/icecompany-tech/iceslab/apps/panel/internal/views/geosets"
)

// Exercise the same reads used for the public catalog, a rollout dry run, and the node card.
// Session-local tables keep the test independent of the operator's catalog and geo files.
func TestManagedRuleListAndOrdinaryRollout(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("PANEL_TEST_DATABASE_URL is not set")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid test database configuration")
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = "pg_temp"
	cfg.MaxConns = 1
	ctx := t.Context()
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("cannot open test pool")
	}
	t.Cleanup(db.Close)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TEMP TABLE geo_sets (
            id uuid, name text, rule_name text, kind text DEFAULT 'geosite', source_type text, source_tag text,
            url text, sha256_source text, refresh_hours int, filename text, format text DEFAULT 'dat',
            status text DEFAULT 'verified', checked_at timestamptz, error text, created_at timestamptz DEFAULT now(),
            updated_at timestamptz DEFAULT now(), current_version_id uuid);
        CREATE TEMP TABLE geo_set_versions (id uuid, version text, sha256 text, source_sha256 text, size_bytes int, fetched_at timestamptz DEFAULT now(), tags jsonb);
        CREATE TEMP TABLE node_geo_pins (geo_set_id uuid, node_id uuid, version_id uuid);
        CREATE TEMP TABLE nodes (id uuid, name text, deleted_at timestamptz, policy_id uuid, dns jsonb, geo jsonb, cores jsonb);
        CREATE TEMP TABLE node_policies (id uuid, name text);
        CREATE TEMP TABLE node_policy_rules (policy_id uuid, match_domain text[], match_ip text[]);
        CREATE TEMP TABLE route_policies (id uuid, name text, ordinal int, direct_domains text[], block_domains text[]);
        CREATE TEMP TABLE cascades (id uuid, name text, hide_hops_from_sub boolean, enabled boolean, created_at timestamptz);
        CREATE TEMP TABLE cascade_hops (cascade_id uuid, node_id uuid, position int);
        CREATE TEMP TABLE cascade_positions (id uuid, cascade_id uuid, position int);
        CREATE TEMP TABLE cascade_position_nodes (position_id uuid, node_id uuid);
        CREATE TEMP TABLE cascade_directions (id uuid, cascade_id uuid);
        CREATE TEMP TABLE cascade_direction_nodes (direction_id uuid, node_id uuid)`)

	plain, managed, oldPlain, oldManaged, currentPlain, currentManaged := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	pinned, noReport, drifted, policy := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO geo_sets(id, name, rule_name, source_type, current_version_id) VALUES
        ($1, 'ordinary', NULL, 'upload', $2), ($3, 'rs-managed', 'a managed list', 'rule-manual', $4)`, plain, currentPlain, managed, currentManaged)
	exec(`INSERT INTO geo_set_versions(id, version, sha256, source_sha256, size_bytes, tags) VALUES
        ($1, 'ordinary-v1', 'old-plain', 'old-plain', 1, '[]'), ($2, 'managed-v1', 'old-managed', 'old-managed', 1, '[]'),
        ($3, 'ordinary-v2', 'new-plain', 'new-plain', 2, '[{"name":"myads"},{"name":"ads"}]'),
        ($4, 'managed-v2', 'new-managed', 'new-managed', 2, '[{"name":"list"}]')`, oldPlain, oldManaged, currentPlain, currentManaged)
	exec(`INSERT INTO node_policies VALUES ($1, 'test policy')`, policy)
	exec(`INSERT INTO node_policy_rules VALUES ($1, ARRAY['ext:ordinary:ads','ext:ordinary:gone','ext:ordinary:gone','ext:rs-managed:list'], '{}')`, policy)
	exec(`INSERT INTO nodes(id, name, policy_id, deleted_at, geo, cores) VALUES
        ($1, 'a', $4, NULL, '{"files":[{"name":"iceslab-ordinary.dat","sha256":"old-plain"}]}', NULL),
        ($2, 'b', $4, NULL, NULL, '{"cores":[{"engine":"singbox"}]}'),
        ($3, 'c', $4, NULL, '{"files":[]}', '{"cores":[{"engine":"xray","installed":true}]}'),
        ($5, 'deleted', $4, now(), NULL, NULL)`, pinned, noReport, drifted, policy, uuid.New())
	exec(`INSERT INTO node_geo_pins VALUES ($1,$2,$3), ($4,$2,$5)`, plain, pinned, oldPlain, managed, oldManaged)
	exec(`SET default_transaction_read_only = on`)

	catalog := routing.NewGeoSets(db)
	view := geoview.New(catalog, routing.RoutePolicies(db), topology.NewReader(db), fleet.NewNodes(db), provisioning.NewPins(db))
	reader := tags.New(catalog)
	list, err := view.List(ctx)
	if err != nil || len(list) != 1 || list[0].ID != plain || list[0].UsedByRules != 3 || list[0].Nodes != (geoview.Nodes{Total: 3, Behind: 1}) {
		t.Fatalf("catalog = %+v, err = %v", list, err)
	}
	var refusal *kernel.Refusal
	_, getErr := view.Get(ctx, managed)
	_, planErr := view.Plan(ctx, managed)
	_, tagsErr := reader.Tags(ctx, managed, "", 10)
	for _, err := range []error{getErr, planErr, tagsErr} {
		if !errors.As(err, &refusal) || refusal.Code != geoview.CodeNotFound {
			t.Fatalf("managed ID visible in ordinary geo API: %v", err)
		}
	}
	page, err := reader.Tags(ctx, plain, "\uFEFFADS\u00A0", 1)
	if err != nil || page.Total != 2 || len(page.Tags) != 1 || page.Tags[0]["name"] != "ads" {
		t.Fatalf("trimmed tag query = %+v, err = %v", page, err)
	}
	plan, err := view.Plan(ctx, plain)
	if err != nil || plan.Version != "ordinary-v2" || len(plan.Nodes) != 3 || len(plan.Breaks) != 1 {
		t.Fatalf("preview = %+v, err = %v", plan, err)
	}
	issue := plan.Breaks[0]
	if issue.Entry != "ext:ordinary:gone" || len(issue.Uses) != 1 || issue.Uses[0].ID != policy {
		t.Fatalf("affected rules = %+v", issue)
	}
	for i, node := range plan.Nodes {
		if node.ID != []uuid.UUID{pinned, noReport, drifted}[i] || node.RestartsXray != (i != 1) || !slices.Equal(node.FilesToSend, []string{"iceslab-ordinary.dat"}) {
			t.Fatalf("plan node %d = %+v", i, node)
		}
		if i == 0 && (node.From == nil || *node.From != "ordinary-v1") || i > 0 && node.From != nil {
			t.Fatalf("source pin for %s = %v", node.Name, node.From)
		}
	}
	uses, err := view.ReadUses(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for id, expectedPlain := range map[uuid.UUID]string{pinned: "ordinary-v1", noReport: "ordinary-v2"} {
		intended, err := view.NodeGeo(ctx, id, uses)
		if err != nil || intended == nil || len(intended.Files) != 2 {
			t.Fatalf("intended = %+v, err = %v", intended, err)
		}
		files := intended.Files
		if files[0].SetID != plain || files[0].SetVersion != expectedPlain || files[1].SetID != managed || files[1].SetVersion != "managed-v2" || files[1].Sha256 != "new-managed" {
			t.Fatalf("node versions = %+v", files)
		}
	}
	var unchanged bool
	err = db.QueryRow(ctx, `SELECT count(*) = 2 AND bool_and(node_id = $1 AND
        ((geo_set_id = $2 AND version_id = $3) OR (geo_set_id = $4 AND version_id = $5))) FROM node_geo_pins`,
		pinned, plain, oldPlain, managed, oldManaged).Scan(&unchanged)
	if err != nil || !unchanged {
		t.Fatalf("pins survived read-only planning = %v, err = %v", unchanged, err)
	}
}
