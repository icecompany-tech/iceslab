package internal_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// owners is who writes each table, 03-domain.md, section 3 (codex, rule 14). The
// tables are Prisma's @@map names in schema public; the snapshot db/public.sql is cut
// from the same schema, so a table it has and this list does not goes red.
func owners() map[string]string {
	o := map[string]string{
		"app_settings":                  "platform",
		"admin_audit_events":            "journal",
		"admin_users":                   "access",
		"api_tokens":                    "access",
		"nodes":                         "fleet",
		"node_bootstrap_tokens":         "fleet",
		"node_core_installations":       "fleet",
		"regions":                       "fleet",
		"keygen_ca":                     "fleet",
		"core_catalog_entries":          "fleet",
		"core_release_sources":          "fleet",
		"catalog_releases":              "fleet",
		"core_release_blobs":            "fleet",
		"xray_catalog_policies":         "fleet",
		"xray_catalog_versions":         "fleet",
		"route_policies":                "routing",
		"named_outbounds":               "routing",
		"routing_presets":               "routing",
		"geo_sets":                      "routing",
		"geo_set_versions":              "routing",
		"geo_blobs":                     "routing",
		"user_traffic":                  "metering",
		"node_user_usage_history":       "metering",
		"node_usage_history":            "metering",
		"node_user_traffic_snapshot":    "metering",
		"dashboard_client_traffic_days": "metering",
		"node_minute_traffic":           "metering",
		"node_stats_poll_cursors":       "metering",
		"torrent_samples":               "metering",
		"profiles":                      "catalog",
		"profile_revisions":             "catalog",
		"profile_node_bindings":         "catalog",
		"hosts":                         "catalog",
		"host_bulk_receipts":            "catalog",
		"operator_recipes":              "catalog",
		"recipe_hidden":                 "catalog",
		// The A-150 reserve: the two models without @@map.
		"binding_public_port_a150_backup": "catalog",
		"host_port_override_a150_backup":  "catalog",
		"cascades":                        "topology",
		"node_policies":                   "topology",
		"node_policy_rules":               "topology",
		"users":                           "subscribers",
		"erased_user_sources":             "subscribers",
		"groups":                          "subscribers",
		"hwid_user_devices":               "subscribers",
		"amneziawg_peers":                 "subscribers",
		"node_geo_pins":                   "provisioning",
		"subscription_request_history":    "delivery",
		"subscription_templates":          "delivery",
		"subscription_template_revisions": "delivery",
		"subscription_template_checks":    "delivery",
		"subscription_response_rules":     "delivery",
		"subscription_events":             "delivery",
	}
	for _, t := range []string{"cascade_hops", "cascade_positions", "cascade_position_nodes", "cascade_directions",
		"cascade_direction_nodes", "cascade_links", "cascade_tunnels"} {
		o[t] = "topology" // cascade_*
	}
	for _, t := range []string{"group_members", "group_profiles", "group_hosts", "group_cascade_exits",
		"group_cascades_off", "group_route_policies"} {
		o[t] = "subscribers" // group_*
	}
	return o
}

// nodeColumns are the columns of nodes that are not Fleet's (03-domain.md, section 8):
// the push's revisions and sync go to Provisioning, the policy to Topology.
func nodeColumns() map[string]string {
	return map[string]string{
		"desired_revision":        "provisioning",
		"applied_revision":        "provisioning",
		"config_changed_at":       "provisioning",
		"last_inbound_sync_at":    "provisioning",
		"last_inbound_sync_error": "provisioning",
		"policy_id":               "topology",
	}
}

// ownerOf is who writes a column of a table.
func ownerOf(table, column string) string {
	if strings.HasPrefix(table, "panel.exit_lease") || strings.HasPrefix(table, "panel.shared_exit_") || table == "panel.native_gre_journal" || table == "panel.native_gre_awg" || table == "panel.native_gre_pairs" || table == "panel.native_gre_pair_history" {
		return "provisioning"
	}
	if strings.HasPrefix(table, "panel.ip_check_") {
		return "provisioning"
	}
	if strings.HasPrefix(table, "panel.product_access_") {
		return "subscribers"
	}
	if table == "panel.node_counter_snapshots" {
		return "metering"
	}
	if table == "panel.subscription_journal_streams" {
		return "delivery"
	}
	if table == "panel.near_limits_receipts" {
		return "alerts"
	}
	switch table {
	case "panel.traffic_reset_windows", "panel.traffic_calendar_reset_times",
		"panel.orphan_reconcile_receipts", "panel.cutover_reconcile_receipts":
		return "subscribers"
	}
	if table == "panel.gre_links" || table == "panel.gre_attempts" {
		return "topology"
	}
	if table == "panel.node_address_inventory" || table == "panel.node_address_expectations" {
		return "fleet"
	}
	if strings.HasPrefix(table, "panel.awg_port_") {
		return "provisioning"
	}
	if table == "panel.entry_roster_epochs" || table == "panel.inbound_retirements" || table == "panel.awg_devices" || table == "panel.awg_deliveries" || table == "panel.awg_owner_issues" || table == "panel.awg_owner_epochs" || table == "panel.awg_binding_modes" || table == "panel.awg_node_protocols" {
		return "provisioning"
	}
	if table == "nodes" {
		if o, ok := nodeColumns()[column]; ok {
			return o
		}
	}
	return owners()[table]
}

func TestEveryTableHasOneOwner(t *testing.T) {
	raw, err := os.ReadFile("../db/public.sql")
	if err != nil {
		t.Fatal(err)
	}
	inSnapshot := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^CREATE TABLE "([^"]+)"`).FindAllStringSubmatch(string(raw), -1) {
		inSnapshot[m[1]] = true
	}
	if len(inSnapshot) == 0 {
		t.Fatal("no tables in the snapshot")
	}
	o := owners()
	for table := range inSnapshot {
		if _, ok := o[table]; !ok {
			t.Errorf("%s has no owner in 03-domain.md, section 3", table)
		}
	}
	for table := range o {
		if !inSnapshot[table] {
			t.Errorf("%s is owned but not in the schema", table)
		}
	}
	for table, ctx := range o {
		if _, ok := levels()[ctx]; !ok && ctx != "platform" {
			t.Errorf("%s: owner %q is not a context", table, ctx)
		}
	}
}

// write is one statement that changes a table, and the columns it sets.
type write struct {
	table   string
	columns []string
}

var (
	insertRe = regexp.MustCompile(`(?is)\bINSERT\s+INTO\s+((?:"?\w+"?\.)?"?\w+"?)\s*(?:\(([^)]*)\))?`)
	updateRe = regexp.MustCompile(`(?is)\bUPDATE\s+((?:"?\w+"?\.)?"?\w+"?)\s+SET\s+(.*?)(?:\bWHERE\b|\bRETURNING\b|\bFROM\b|;|$)`)
	deleteRe = regexp.MustCompile(`(?is)\bDELETE\s+FROM\s+(?:ONLY\s+)?((?:"?\w+"?\.)?"?\w+"?)`)
	// TRUNCATE names one table or several; MERGE writes its target; COPY ... FROM loads
	// a table (COPY ... TO only reads).
	truncateRe = regexp.MustCompile(`(?is)\bTRUNCATE\s+(?:TABLE\s+)?(?:ONLY\s+)?(.+?)(?:\s+(?:RESTART|CONTINUE|CASCADE|RESTRICT)\b|;|$)`)
	mergeRe    = regexp.MustCompile(`(?is)\bMERGE\s+INTO\s+(?:ONLY\s+)?((?:"?\w+"?\.)?"?\w+"?)`)
	copyRe     = regexp.MustCompile(`(?is)\bCOPY\s+((?:"?\w+"?\.)?"?\w+"?)\s*(?:\([^)]*\))?\s*FROM\b`)
	setColRe   = regexp.MustCompile(`(?i)"?(\w+)"?\s*=`)
)

// writesIn reads the statements of a queries.sql that change a table.
func writesIn(sql string) []write {
	var out []write
	for _, m := range insertRe.FindAllStringSubmatch(sql, -1) {
		w := write{table: strings.ReplaceAll(m[1], `"`, "")}
		for _, c := range strings.Split(m[2], ",") {
			if c = strings.Trim(strings.TrimSpace(c), `"`); c != "" {
				w.columns = append(w.columns, c)
			}
		}
		out = append(out, w)
	}
	for _, m := range updateRe.FindAllStringSubmatch(sql, -1) {
		w := write{table: strings.ReplaceAll(m[1], `"`, "")}
		for _, c := range setColRe.FindAllStringSubmatch(m[2], -1) {
			w.columns = append(w.columns, c[1])
		}
		out = append(out, w)
	}
	for _, re := range []*regexp.Regexp{deleteRe, mergeRe, copyRe} {
		for _, m := range re.FindAllStringSubmatch(sql, -1) {
			out = append(out, write{table: strings.ReplaceAll(m[1], `"`, "")})
		}
	}
	for _, m := range truncateRe.FindAllStringSubmatch(sql, -1) {
		for _, t := range strings.Split(m[1], ",") {
			if t = strings.Trim(strings.TrimSpace(t), `\"`); t != "" {
				out = append(out, write{table: t})
			}
		}
	}
	return out
}

// wrongWrites says which writes of a context's queries belong to another owner.
func wrongWrites(ctx, sql string) []string {
	var bad []string
	for _, w := range writesIn(sql) {
		if ownerOf(w.table, "") == "" {
			bad = append(bad, w.table+": no such owned table")
			continue
		}
		if len(w.columns) == 0 {
			// A delete or an insert without a column list takes the whole row.
			if o := ownerOf(w.table, ""); o != ctx {
				bad = append(bad, w.table+" is "+o+"'s")
			}
			continue
		}
		for _, c := range w.columns {
			if o := ownerOf(w.table, c); o != ctx {
				bad = append(bad, w.table+"."+c+" is "+o+"'s")
			}
		}
	}
	return bad
}

func TestTheRegistryCheckItself(t *testing.T) {
	for _, c := range []struct {
		name, ctx, sql string
		bad            bool
	}{
		{"own table", "access", `UPDATE api_tokens SET last_used_at = $2 WHERE id = $1;`, false},
		{"another's table", "access", `UPDATE users SET status = $2 WHERE id = $1;`, true},
		{"nodes, Fleet's column", "fleet", `UPDATE nodes SET status = $2, last_status_change = now() WHERE id = $1;`, false},
		{"nodes, Provisioning's column from Fleet", "fleet", `UPDATE "nodes" SET "desired_revision" = $2 WHERE id = $1;`, true},
		{"nodes, Provisioning's column from Provisioning", "provisioning", `UPDATE nodes SET applied_revision = $2 WHERE id = $1 RETURNING id;`, false},
		{"nodes, the policy from Topology", "topology", `UPDATE nodes SET policy_id = $2 WHERE id = $1;`, false},
		{"nodes, the policy from Fleet", "fleet", `UPDATE nodes SET name = $2, policy_id = $3 WHERE id = $1;`, true},
		{"insert into another's", "catalog", `INSERT INTO group_profiles (group_id, profile_id) VALUES ($1, $2);`, true},
		{"insert into own", "subscribers", `INSERT INTO "group_profiles" ("group_id", "profile_id") VALUES ($1, $2);`, false},
		{"delete another's", "fleet", `DELETE FROM profile_node_bindings WHERE node_id = $1;`, true},
		{"own private table", "provisioning", `INSERT INTO "panel"."entry_roster_epochs" (node_id) VALUES ($1);`, false},
		{"another private table", "fleet", `DELETE FROM panel.entry_roster_epochs WHERE node_id=$1;`, true},
		{"a table nobody owns", "fleet", `DELETE FROM nowhere;`, true},
		{"a read", "views", `SELECT * FROM users JOIN nodes ON true;`, false},
		{"truncate another's", "metering", `TRUNCATE TABLE users CASCADE;`, true},
		{"truncate own and another's", "metering", `TRUNCATE user_traffic, node_usage_history, users;`, true},
		{"truncate own", "metering", `TRUNCATE ONLY user_traffic RESTART IDENTITY;`, false},
		{"merge into another's", "catalog", `MERGE INTO groups g USING x ON g.id = x.id WHEN MATCHED THEN UPDATE SET name = x.name;`, true},
		{"merge into own", "catalog", `MERGE INTO hosts h USING x ON h.id = x.id WHEN NOT MATCHED THEN INSERT (id) VALUES (x.id);`, false},
		{"copy into another's", "delivery", `COPY users (id, username) FROM STDIN;`, true},
		{"copy into own", "delivery", `COPY subscription_request_history FROM STDIN;`, false},
		{"copy out of another's is a read", "delivery", `COPY users TO STDOUT;`, false},
		{"alerts receipt", "alerts", `INSERT INTO panel.near_limits_receipts (recipient, day, job_id, attempt, state) VALUES ($1, $2, $3, $4, $5);`, false},
		{"another context alerts receipt", "delivery", `INSERT INTO panel.near_limits_receipts (recipient, day, job_id, attempt, state) VALUES ($1, $2, $3, $4, $5);`, true},
		{"unknown receipt lookalike", "alerts", `INSERT INTO panel.near_limits_receipts_shadow (recipient) VALUES ($1);`, true},
	} {
		if got := len(wrongWrites(c.ctx, c.sql)) > 0; got != c.bad {
			t.Errorf("%s: broken = %v, want %v (%v)", c.name, got, c.bad, wrongWrites(c.ctx, c.sql))
		}
	}
}

func TestEveryWriteIsTheOwners(t *testing.T) {
	seen := 0
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != "queries.sql" {
			return err
		}
		ctx := strings.Split(filepath.ToSlash(path), "/")[0]
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		seen++
		for _, why := range wrongWrites(ctx, string(raw)) {
			t.Errorf("%s: %s", filepath.ToSlash(path), why)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen == 0 {
		t.Fatal("no queries.sql found: the walk is in the wrong place")
	}
}

// foreignKey is one constraint as information_schema has it.
type foreignKey struct {
	name, table, column, refTable, deleteRule string
}

// keysTakenOffAtStepTwo are the 36 foreign keys between owners the schema has
// today (03-domain.md, section 8, refers here). All of them come off at step 2 of
// C2, each only once its replacement, a refusal in words or an event handler, is
// in the code and in a scenario. A key not in this list goes red: rule 14 allows no
// new one. The value names the owners and ON DELETE; the eight with a model line
// are the cascading keys the section first named.
func keysTakenOffAtStepTwo() map[string]string {
	return map[string]string{
		"group_profiles_profile_id_fkey":                 "subscribers -> catalog, CASCADE, squads.prisma:7",
		"group_hosts_host_id_fkey":                       "subscribers -> catalog, CASCADE, squads.prisma:36",
		"group_cascade_exits_cascade_id_fkey":            "subscribers -> topology, CASCADE, squads.prisma:114",
		"group_cascades_off_cascade_id_fkey":             "subscribers -> topology, CASCADE, squads.prisma:145",
		"group_route_policies_policy_id_fkey":            "subscribers -> routing, CASCADE, squads.prisma:160",
		"user_traffic_user_id_fkey":                      "metering -> subscribers, CASCADE, users.prisma:106",
		"amneziawg_peers_profile_id_fkey":                "subscribers -> catalog, CASCADE, users.prisma:129",
		"node_user_usage_history_user_id_fkey":           "metering -> subscribers, CASCADE, nodes.prisma:323",
		"admin_audit_events_actor_id_fkey":               "journal -> access, SET NULL",
		"cascades_entry_policy_id_fkey":                  "topology -> routing, RESTRICT",
		"cascade_hops_node_id_fkey":                      "topology -> fleet, RESTRICT",
		"cascade_position_nodes_node_id_fkey":            "topology -> fleet, RESTRICT",
		"cascade_directions_outbound_id_fkey":            "topology -> routing, RESTRICT",
		"cascade_direction_nodes_node_id_fkey":           "topology -> fleet, RESTRICT",
		"cascade_links_from_node_id_fkey":                "topology -> fleet, RESTRICT",
		"cascade_links_to_node_id_fkey":                  "topology -> fleet, RESTRICT",
		"cascade_tunnels_from_node_id_fkey":              "topology -> fleet, RESTRICT",
		"cascade_tunnels_to_node_id_fkey":                "topology -> fleet, RESTRICT",
		"node_geo_pins_node_id_fkey":                     "provisioning -> fleet, CASCADE",
		"node_geo_pins_geo_set_id_fkey":                  "provisioning -> routing, CASCADE",
		"node_geo_pins_version_id_fkey":                  "provisioning -> routing, NO ACTION",
		"node_user_usage_history_node_id_fkey":           "metering -> fleet, RESTRICT",
		"node_usage_history_node_id_fkey":                "metering -> fleet, RESTRICT",
		"node_minute_traffic_node_id_fkey":               "metering -> fleet, CASCADE",
		"node_stats_poll_cursors_node_id_fkey":           "metering -> fleet, CASCADE",
		"torrent_samples_node_id_fkey":                   "metering -> fleet, CASCADE",
		"torrent_samples_user_id_fkey":                   "metering -> subscribers, CASCADE",
		"profile_node_bindings_node_id_fkey":             "catalog -> fleet, RESTRICT",
		"groups_custom_routing_preset_id_fkey":           "subscribers -> routing, RESTRICT",
		"group_cascade_exits_direction_id_fkey":          "subscribers -> topology, SET NULL",
		"group_cascade_exits_exit_node_id_fkey":          "subscribers -> fleet, CASCADE",
		"subscription_events_user_id_fkey":               "delivery -> subscribers, CASCADE",
		"subscription_events_performed_by_admin_id_fkey": "delivery -> access, SET NULL",
		"subscription_request_history_user_id_fkey":      "delivery -> subscribers, CASCADE",
		"users_custom_routing_preset_id_fkey":            "subscribers -> routing, RESTRICT",
		"user_traffic_last_connected_node_id_fkey":       "metering -> fleet, SET NULL",
	}
}

// A key between two owners is one of keysTakenOffAtStepTwo or a failure. Needs the old backend's
// schema in PANEL_TEST_DATABASE_URL (CI migrates one); without it this fails with
// the reason rather than passing on nothing.
func TestNoNewForeignKeyBetweenOwners(t *testing.T) {
	url := os.Getenv("PANEL_TEST_DATABASE_URL")
	if url == "" {
		t.Fatal("PANEL_TEST_DATABASE_URL is not set: this test reads information_schema of a database migrated by the old backend (pnpm exec prisma migrate deploy), there is nothing to check without it")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("PANEL_TEST_DATABASE_URL: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, `
		SELECT tc.constraint_name, kcu.table_name, kcu.column_name, ccu.table_name, rc.delete_rule
		FROM information_schema.table_constraints tc
		JOIN information_schema.key_column_usage kcu
		  ON kcu.constraint_name = tc.constraint_name AND kcu.table_schema = tc.table_schema
		JOIN information_schema.constraint_column_usage ccu
		  ON ccu.constraint_name = tc.constraint_name AND ccu.table_schema = tc.table_schema
        JOIN information_schema.referential_constraints rc
          ON rc.constraint_name = tc.constraint_name AND rc.constraint_schema = tc.constraint_schema
		WHERE tc.constraint_type = 'FOREIGN KEY' AND tc.table_schema = 'public'`)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (foreignKey, error) {
		var k foreignKey
		err := r.Scan(&k.name, &k.table, &k.column, &k.refTable, &k.deleteRule)
		return k, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) == 0 {
		t.Fatal("no foreign keys: the database is not migrated")
	}
	listed := keysTakenOffAtStepTwo()
	present := map[string]bool{}
	var cross []string
	for _, k := range keys {
		from, to := ownerOf(k.table, k.column), owners()[k.refTable]
		if from == "" || to == "" {
			t.Errorf("%s: %s.%s -> %s has a table with no owner", k.name, k.table, k.column, k.refTable)
			continue
		}
		if from == to {
			continue
		}
		cross = append(cross, k.name)
		present[k.name] = true
		signature := from + " -> " + to + ", " + k.deleteRule
		entry, ok := listed[k.name]
		if !ok {
			t.Errorf("%s: a new key between %s (%s.%s) and %s (%s): rule 14", k.name, from, k.table, k.column, to, k.refTable)
		} else if entry != signature && !strings.HasPrefix(entry, signature+", ") {
			t.Errorf("%s: actual %q, registered %q", k.name, signature, entry)
		}
	}
	for name := range listed {
		if !present[name] {
			t.Errorf("%s is listed but is no longer a foreign key between owners", name)
		}
	}
	sort.Strings(cross)
	t.Logf("keys between owners: %d, listed %d", len(cross), len(listed))
}
