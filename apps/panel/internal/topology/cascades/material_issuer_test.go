package cascades

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract/linkmaterial"
)

func TestMaterialPlanTracksNamedExitAndStepOptions(t *testing.T) {
	a, b, c, outbound := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	entry, vless, tuic, awg, direct, cubic := "xray", "vless", "tuic", "awg", "direct", "cubic"
	positions := []input.Position{
		{NodeIDs: []uuid.UUID{b}, Position: 1, LinkProtocol: &tuic, LinkParams: &input.LinkParams{Congestion: &cubic, Underlay: &awg}},
		{NodeIDs: []uuid.UUID{a}, Position: 0, EntryProtocol: &entry, LinkProtocol: &vless},
	}
	directions := []DirectionPlan{
		{ID: uuid.New(), Tag: 42, Input: input.Direction{NodeIDs: []uuid.UUID{c}, LinkParams: &input.LinkParams{Underlay: &direct}}},
		{ID: uuid.New(), Tag: 5, Input: input.Direction{OutboundID: &outbound}},
	}
	actual, err := planLegs(positions, directions)
	if err != nil {
		t.Fatal(err)
	}
	want := []legPlan{
		{key: legKey{nodePair{a, b}, 42}, port: 24000, cell: "vless"},
		{key: legKey{nodePair{a, b}, 5}, port: 24000, cell: "vless"},
		{key: legKey{nodePair{b, c}, 42}, port: 24001, cell: "tuic", congestion: "cubic"},
	}
	if !slices.Equal(actual, want) || positions[0].Position != 1 {
		t.Fatal("topology changed the input order or misplaced a leg")
	}
	positions[1].LinkProtocol = &tuic
	if _, err := planLegs(positions, directions); !errors.Is(err, ErrInvalidWrite) {
		t.Fatal("ambiguous transit accepted")
	}
}

func TestMaterialLinksRetainReceiverAcrossPoolGrowth(t *testing.T) {
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	for _, cell := range []string{"vless", "shadowsocks", "tuic", "hy2"} {
		t.Run(cell, func(t *testing.T) {
			first := legPlan{key: legKey{nodePair{a, c}, 13}, port: 24000, cell: cell}
			extra := legPlan{key: legKey{nodePair{b, c}, 13}, port: 24000, cell: cell}
			initial, err := issueLinkMaterials([]legPlan{first}, nil)
			if err != nil {
				t.Fatal(err)
			}
			old := linkmaterial.ParseLinkCred(initial[0].Config)
			if old == nil {
				t.Fatal("issuer produced an unreadable initial credential")
			}
			saved := map[legKey]linkmaterial.LinkCred{first.key: *old}
			grown, err := issueLinkMaterials([]legPlan{extra, first}, saved)
			if err != nil || len(grown) != 2 {
				t.Fatal("pool growth failed", err)
			}
			if !bytes.Equal(initial[0].Config, grown[1].Config) {
				t.Fatal("growing pool rotated existing credential")
			}
			other := linkmaterial.ParseLinkCred(grown[0].Config)
			if other == nil {
				t.Fatal("issuer produced an unreadable second credential")
			}
			if cell == "vless" {
				if other.Reality.PublicKey != old.Reality.PublicKey || other.UUID == old.UUID || other.Reality.ShortID == old.Reality.ShortID {
					t.Fatal("REALITY did not keep receiver and per-leg client identities")
				}
				return
			}
			if !reflect.DeepEqual(old, other) {
				t.Fatal("pool sender cannot use shared listener")
			}
			conflict := *other
			switch cell {
			case "shadowsocks":
				conflict.Psk = "changed"
			case "hy2":
				conflict.AuthPassword = "changed"
			case "tuic":
				conflict.Password = "changed"
			}
			saved[extra.key] = conflict
			if rows, err := issueLinkMaterials([]legPlan{extra, first}, saved); !errors.Is(err, ErrSharedListenerCredentials) || len(rows) != 0 {
				t.Fatal("conflicting receiver must refuse without a partial result")
			}
		})
	}
}

func TestMaterialLegacyChainAndBalancerOwners(t *testing.T) {
	entry, cell := "xray", "vless"
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	hops := []input.Hop{{NodeID: a, Position: 0, EntryProtocol: &entry, LinkProtocol: &cell}, {NodeID: b, Position: 1, LinkProtocol: &cell}, {NodeID: c, Position: 2}}
	chain, err := planLegacyLegs("chain", hops)
	if err != nil || len(chain) != 2 || chain[1].pair != (nodePair{b, c}) || chain[1].owner.NodeID != b {
		t.Fatal("chain did not assign credentials to originating hop", err)
	}
	hops[1].LinkProtocol = nil
	balancer, err := planLegacyLegs("balancer", hops)
	if err != nil || len(balancer) != 2 || balancer[1].pair != (nodePair{a, c}) || balancer[1].owner.NodeID != c || balancer[1].port != 24001 {
		t.Fatal("balancer did not assign credentials to exit", err)
	}
	previous := linkmaterial.LinkCred{Protocol: "vless", UUID: uuid.NewString(), Port: 24001}
	result, err := issueHopMaterials(balancer, map[nodePair]linkmaterial.LinkCred{{a, c}: previous})
	if err != nil || len(result) != 2 || !reflect.DeepEqual(linkmaterial.ParseLinkCred(result[1].Config), &previous) {
		t.Fatal("saved legacy hop changed", err)
	}
}

func TestMaterialTunnelKeepsRowAndReusesReleasedSlot(t *testing.T) {
	a, b, c := uuid.New(), uuid.New(), uuid.New()
	cred, err := linkmaterial.NewTunnelCred()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(cred)
	if err != nil {
		t.Fatal(err)
	}
	kept := savedTunnel{id: uuid.New(), pair: nodePair{a, b}, index: 4, port: 27004, config: raw}
	old := savedTunnel{id: uuid.New(), pair: nodePair{b, c}, index: 1, port: 27001, config: raw}
	plans := []legPlan{{key: legKey{kept.pair, 9}, awg: true}, {key: legKey{nodePair{a, c}, 9}, awg: true}, {key: legKey{nodePair{a, c}, 10}, awg: true}}
	missing, dropped := tunnelChanges(plans, []savedTunnel{kept, old})
	if !slices.Equal(missing, []nodePair{{a, c}}) || !slices.Equal(dropped, []uuid.UUID{old.id}) {
		t.Fatal("tunnel changes would rotate or duplicate a tunnel")
	}
	indexes, err := freeTunnelIndexes(map[int]bool{0: true, 4: true}, 2)
	if err != nil || !slices.Equal(indexes, []int{1, 2}) {
		t.Fatal("released indexes not reusable")
	}
	if _, err := freeTunnelIndexes(nil, maxTunnelIndex+2); err == nil {
		t.Fatal("accepted more than panel-wide limit")
	}
}

// Exercise the real SQL reads and advisory lock inside a rollback-only fixture.
func TestStoredMaterialIssuerPostgres(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set PANEL_TEST_DATABASE_URL to exercise PostgreSQL")
	}
	ctx := t.Context()
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("connect to test database")
	}
	t.Cleanup(func() { _ = db.Close(ctx) })
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	id, from, to := uuid.New(), uuid.New(), uuid.New()
	for _, n := range []uuid.UUID{from, to} {
		exec("INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at) VALUES($1,$2,$3,'fixture',now())", n, n.String(), n.String()+".test")
	}
	exec("INSERT INTO cascades(id,name,updated_at) VALUES($1,$2,now())", id, id.String())
	entry, cell, awg := "xray", "vless", "awg"
	req := TopologyMaterialRequest{CascadeID: id, Mode: "chain", Positions: []input.Position{{NodeIDs: []uuid.UUID{from}, EntryProtocol: &entry, LinkProtocol: &cell, LinkParams: &input.LinkParams{Underlay: &awg}}}, Directions: []input.Direction{{NodeIDs: []uuid.UUID{to}}}}
	req.DirectionPlans = []DirectionPlan{{ID: uuid.New(), Tag: 37, Input: req.Directions[0]}}
	issuer := StoredMaterialIssuer{}
	created, err := issuer.Issue(ctx, tx, req)
	if err != nil || len(created.Links) != 1 || len(created.Tunnels) != 1 || len(created.DroppedTunnelIDs) != 0 {
		t.Fatal("initial issuance failed", err)
	}
	l, tun := created.Links[0], created.Tunnels[0]
	exec("INSERT INTO cascade_links(id,cascade_id,from_node_id,to_node_id,direction_tag,protocol,config,port) VALUES($1,$2,$3,$4,$5,$6,$7,$8)", uuid.New(), id, from, to, l.DirectionTag, l.Protocol, l.Config, l.Port)
	tunnelID := uuid.New()
	exec("INSERT INTO cascade_tunnels(id,cascade_id,from_node_id,to_node_id,index,port,config) VALUES($1,$2,$3,$4,$5,$6,$7)", tunnelID, id, from, to, tun.Index, tun.Port, tun.Config)
	repeated, err := issuer.Issue(ctx, tx, req)
	if err != nil || len(repeated.Tunnels) != 0 || len(repeated.DroppedTunnelIDs) != 0 || len(repeated.Links) != 1 || !bytes.Equal(l.Config, repeated.Links[0].Config) {
		t.Fatal("repeat changed live credentials", err)
	}
	req.Positions[0].LinkParams = nil
	direct, err := issuer.Issue(ctx, tx, req)
	if err != nil || !slices.Equal(direct.DroppedTunnelIDs, []uuid.UUID{tunnelID}) {
		t.Fatal("direct underlay did not prune old tunnel", err)
	}
}
