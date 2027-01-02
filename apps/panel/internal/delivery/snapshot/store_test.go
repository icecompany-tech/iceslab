package snapshot_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/jackc/pgx/v5"
)

func projectionTables(t *testing.T) (context.Context, pgx.Tx, func(string, ...any)) {
	t.Helper()
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("missing test database")
		}
		t.Skip("no test database")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"app_settings", "hosts", "profile_node_bindings", "profiles", "nodes", "regions", "cascades", "cascade_positions", "cascade_position_nodes", "cascade_hops", "cascade_directions", "cascade_direction_nodes", "named_outbounds", "group_cascades_off", "group_cascade_exits", "route_policies", "group_route_policies"} {
		table := pgx.Identifier{name}.Sanitize()
		exec("CREATE TEMP TABLE " + table + " AS SELECT * FROM public." + table + " WITH NO DATA")
	}
	return ctx, tx, exec
}

func TestDirectProjectionPreservesProfileWithJSONNullOverride(t *testing.T) {
	ctx, tx, exec := projectionTables(t)
	fullConfigTables(exec)
	settings := func(size int, perNode bool) {
		t.Helper()
		got, err := snapshot.ReadDirectSettings(ctx, tx)
		if err != nil || got.EntryPoolSize != size || got.PerNode != perNode {
			t.Fatalf("settings: %+v, %v", got, err)
		}
	}
	settings(0, false)
	exec(`INSERT INTO app_settings(key,value) VALUES ('subscriptionEntryPoolSize','2.9'), ('subscriptionLinkShape','"per-node"')`)
	settings(2, true)
	exec(`UPDATE app_settings SET value='"2"' WHERE key='subscriptionEntryPoolSize'`)
	settings(0, true)
	node, profile, binding, host := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO nodes(id,name,address,country_code,status) VALUES ($1,'Node','node.example:1234','DE','online')`, node)
	exec(`INSERT INTO profiles(id,protocol,enabled,config) VALUES ($1,'xray',true,'{"subprotocol":"trojan","security":"tls","tlsServerName":"sni.example","realityPrivateKey":"fixture-server-only"}')`, profile)
	exec(`INSERT INTO profile_node_bindings(id,profile_id,node_id,enabled,port,public_port,overrides) VALUES ($1,$2,$3,true,9443,443,'null'::jsonb)`, binding, profile, node)
	exec(`INSERT INTO hosts(id,binding_id,remark,enabled,address_override,is_hidden,allow_insecure) VALUES ($1,$2,'Default',true,'front.example',false,false)`, host, binding)
	get := func() snapshot.DirectHost {
		t.Helper()
		rows, err := snapshot.ReadDirectHosts(ctx, tx)
		if err != nil || len(rows) != 1 {
			t.Fatalf("projection count %d, error %v", len(rows), err)
		}
		return rows[0]
	}
	exec(`UPDATE hosts SET disable_for_formats=ARRAY['raw',NULL]::text[] WHERE id=$1`, host)
	h := get()
	if h.NodeID != node.String() || h.BindingID != binding.String() || h.Weight != 500 {
		t.Fatal("missing direct host selection metadata")
	}
	if !h.RawDisabled || h.PlainDisabled {
		t.Fatal("nullable array element blocked a format or invalidated the catalog")
	}
	if h.Kind != "trojan" || h.Link.SecurityLayer != "tls" || h.Link.SNI != "sni.example" || h.Link.Host != "front.example" || h.Link.Port != 443 || h.Link.Name != "🇩🇪 Node" {
		t.Fatal("profile, host or binding projection mismatch")
	}
	raw, err := json.Marshal(h)
	if err != nil || bytes.Contains(raw, []byte("fixture-server-only")) {
		t.Fatal("unexpected projection of server field")
	}
	exec(`UPDATE profile_node_bindings SET overrides='{"tlsServerName":"override.example"}' WHERE id=$1`, binding)
	if get().Link.SNI != "override.example" {
		t.Fatal("binding override not used")
	}
	exec(`UPDATE hosts SET sni_override='host.example' WHERE id=$1`, host)
	if get().Link.SNI != "host.example" {
		t.Fatal("host override not used")
	}
	exec(`UPDATE profile_node_bindings SET overrides='{"path":{"private":"fixture-bad-option"}}' WHERE id=$1`, binding)
	h = get()
	raw, err = json.Marshal(h)
	if err != nil || h.Kind != "unsupported" || bytes.Contains(raw, []byte("fixture-bad-option")) {
		t.Fatal("malformed host must not export arbitrary nested data")
	}
}

func TestPublishedCascadeTopologyUsesLiveOwnerAndPublicExitMetadata(t *testing.T) {
	ctx, tx, exec := projectionTables(t)
	entry, exit, other := uuid.New(), uuid.New(), uuid.New()
	c, loser, pos, dir, custom, dangling := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	profile, squad, outbound := uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO profiles(id,protocol,enabled,config) VALUES ($1,'xray',true,'{}')`, profile)
	for i, n := range []uuid.UUID{entry, exit, other} {
		b := uuid.New()
		exec(`INSERT INTO nodes(id,name,address,country_code,status) VALUES ($1,'Test','node.example','NL','online')`, n)
		exec(`INSERT INTO profile_node_bindings(id,profile_id,node_id,port,enabled) VALUES ($1,$2,$3,$4,true)`, b, profile, n, 443+i)
		exec(`INSERT INTO hosts(id,binding_id,remark,enabled,is_hidden) VALUES ($1,$2,'Default',true,false)`, uuid.New(), b)
	}
	exec(`INSERT INTO cascades(id,name,mode,enabled,hide_hops_from_sub,auto_profile,created_at)
	VALUES ($1,'First','chain',true,true,true,'2026-01-01'),($2,'Later','chain',true,true,false,'2026-02-01')`, c, loser)
	exec(`INSERT INTO cascade_positions(id,cascade_id,position,entry_protocol) VALUES ($1,$2,0,'xray')`, pos, c)
	exec(`INSERT INTO cascade_position_nodes(position_id,node_id) VALUES ($1,$2)`, pos, entry)
	exec(`INSERT INTO named_outbounds(id,name,country_code,config) VALUES ($1,'Public name','DE','{"password":"fixture-not-for-snapshot"}')`, outbound)
	exec(`INSERT INTO cascade_directions(id,cascade_id,tag,outbound_id) VALUES ($1,$2,1,NULL),($3,$2,3,$4),($5,$2,5,NULL)`, dir, c, custom, outbound, dangling)
	exec(`INSERT INTO cascade_direction_nodes(direction_id,node_id) VALUES ($1,$2)`, dir, exit)
	exec(`INSERT INTO cascade_hops(cascade_id,node_id,position) VALUES ($1,$2,0),($1,$3,1)`, loser, other, exit)
	exec(`INSERT INTO group_cascade_exits(cascade_id,group_id,direction_id,exit_node_id) VALUES ($1,$2,NULL,NULL)`, c, squad)
	load := func() (map[string]snapshot.DirectHost, []snapshot.CascadeRecord) {
		t.Helper()
		hosts, err := snapshot.ReadDirectHosts(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := snapshot.ReadCascadeRecords(ctx, tx, hosts)
		if err != nil {
			t.Fatal(err)
		}
		byNode := map[string]snapshot.DirectHost{}
		for _, h := range hosts {
			byNode[h.NodeID] = h
		}
		return byNode, rows
	}
	hosts, rows := load()
	if len(hosts) != 2 || hosts[entry.String()].Kind != "cascade-vless" || hosts[other.String()].Kind != "vless" {
		t.Fatal("entry, hidden exit or dead claimant projected incorrectly")
	}
	if len(rows) != 4 || rows[1].Tag != 1 || rows[1].Name != "🇳🇱 First → NL" || rows[2].Tag != 3 || rows[2].Name != "🇩🇪 First → DE" || rows[3].Type != "allow" || rows[3].ExitKey != "" {
		t.Fatalf("wrong usable directions or dangling restriction: %d records", len(rows))
	}
	raw, err := json.Marshal(rows)
	if err != nil || bytes.Contains(raw, []byte("fixture-not-for-snapshot")) {
		t.Fatal("outbound config entered the snapshot")
	}
	exec(`UPDATE cascades SET hide_hops_from_sub=false WHERE id=$1`, c)
	hosts, _ = load()
	if hosts[exit.String()].Kind != "vless" {
		t.Fatal("visible standalone exit missing")
	}
	exec(`UPDATE cascade_positions SET entry_protocol='hysteria' WHERE id=$1`, pos)
	hosts, _ = load()
	if hosts[entry.String()].Kind != "vless" {
		t.Fatal("chain-only protocol tagged the independent Xray host")
	}
	exec(`UPDATE profiles SET protocol='hysteria' WHERE id=$1`, profile)
	hosts, _ = load()
	if hosts[entry.String()].ChainGate != c.String() || hosts[exit.String()].ChainGate != "" {
		t.Fatal("wrong chain-only node gate")
	}
}

func TestGRESnapshotMarksTopologyAndOmitsLatePolicyGrant(t *testing.T) {
	ctx, tx, exec := projectionTables(t)
	cascade, position, direction, exitNode, policy, squad := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO cascades(id,name,mode,enabled,auto_profile,created_at)
		VALUES ($1,'GRE','chain',true,false,'2026-01-01')`, cascade)
	exec(`INSERT INTO cascade_positions(id,cascade_id,position,entry_protocol,link_params)
		VALUES ($1,$2,0,'xray','{"underlay":"gre"}')`, position, cascade)
	exec(`INSERT INTO nodes(id,name,address,country_code,status) VALUES ($1,'GRE exit','exit.example','DE','online')`, exitNode)
	exec(`INSERT INTO cascade_directions(id,cascade_id,tag,link_params) VALUES ($1,$2,1,NULL)`, direction, cascade)
	exec(`INSERT INTO cascade_direction_nodes(direction_id,node_id) VALUES ($1,$2)`, direction, exitNode)
	hosts := []snapshot.DirectHost{{Kind: "cascade-vless", CascadeID: cascade.String()}}
	rows, err := snapshot.ReadCascadeRecords(ctx, tx, hosts)
	if err != nil || len(rows) != 2 || !rows[0].Gre || rows[1].Type != "exit" {
		t.Fatalf("GRE topology was not projected: rows=%+v err=%v", rows, err)
	}

	exec(`INSERT INTO route_policies(id,name,ordinal,direct_domains,block_domains,updated_at)
		VALUES ($1,'Late filter',2,'{}','{"geosite:ads"}',now())`, policy)
	exec(`INSERT INTO group_route_policies(group_id,policy_id) VALUES ($1,$2)`, squad, policy)
	rows, err = snapshot.ReadCascadeRecords(ctx, tx, hosts)
	if err != nil || len(rows) != 2 || rows[0].Type != "plan" || !rows[0].Gre || rows[1].Type != "exit" {
		t.Fatalf("late policy grant leaked into a pure GRE subscription snapshot: rows=%+v err=%v", rows, err)
	}
	for _, underlay := range []string{"direct", "awg"} {
		exec(`UPDATE cascade_directions SET link_params=$1::jsonb WHERE id=$2`, `{"underlay":"`+underlay+`"}`, direction)
		rows, err = snapshot.ReadCascadeRecords(ctx, tx, hosts)
		if err != nil || len(rows) != 3 || rows[0].Gre || rows[2].Type != "policy" {
			t.Fatalf("%s override changed policy projection incorrectly: rows=%+v err=%v", underlay, rows, err)
		}
	}
}

func TestTopNProjectionUsesRegionWithoutChangingTheCountryLabel(t *testing.T) {
	ctx, tx, exec := projectionTables(t)
	region, node, profile, binding, host := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO regions(id,code) VALUES ($1,'NL')`, region)
	exec(`INSERT INTO nodes(id,name,address,country_code,region_id,status) VALUES ($1,'Node','node.example:1234','RU',$2,'online')`, node, region)
	exec(`INSERT INTO profiles(id,protocol,enabled,config) VALUES ($1,'xray',true,'{"security":"none"}')`, profile)
	exec(`INSERT INTO profile_node_bindings(id,profile_id,node_id,enabled,port,overrides) VALUES ($1,$2,$3,true,443,'null')`, binding, profile, node)
	exec(`INSERT INTO hosts(id,binding_id,remark,enabled,is_hidden) VALUES ($1,$2,'Default',true,false)`, host, binding)
	hosts, err := snapshot.ReadDirectHosts(ctx, tx)
	if err != nil || len(hosts) != 1 {
		t.Fatalf("region fixture did not yield one host: %v", err)
	}
	if hosts[0].RegionCode != "NL" || hosts[0].Link.Name != "🇷🇺 Node" {
		t.Fatal("node country was confused with its region")
	}
	image := sample()
	image.DirectHosts, image.DirectSettings = hosts, &snapshot.DirectSettings{}
	encoded, err := snapshot.Encode(image)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := snapshot.Decode(bytes.NewReader(encoded))
	if err != nil || len(decoded.DirectHosts) != 1 || decoded.DirectHosts[0].RegionCode != "NL" {
		t.Fatalf("region was lost in v1: %v", err)
	}
}
