package snapshot_test

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

func TestRequestPolicyFromActiveRows(t *testing.T) {
	ctx, tx, exec := projectionTables(t)
	fullConfigTables(exec)
	read := func() *snapshot.RequestPolicy {
		t.Helper()
		got, err := snapshot.ReadDirectSettings(ctx, tx)
		if err != nil || got.Full.RequestPolicy == nil {
			t.Fatalf("policy read: %v", err)
		}
		return got.Full.RequestPolicy
	}
	if got := read(); got.DefaultFormat != "plain" || len(got.Rules) != 0 || len(got.Templates) != 0 {
		t.Fatal("new catalog should use the code defaults")
	}
	id := func(n int) string { u := uuid.Nil; u[15] = byte(n); return u.String() }
	exec(`INSERT INTO app_settings(key,value) VALUES ('subscriptionDefaultFormat','"singbox"')`)
	exec(`INSERT INTO subscription_response_rules(id,priority,created_at,enabled,ua_pattern,format,template_name) VALUES
		($3,10,'2026-01-02',true,'(?i)abc','clash','Work'),($2,10,'2026-01-01',true,'^alpha','singbox',NULL),
		($1,10,'2026-01-01',true,'^beta','json',NULL),($4,3,'2026-01-03',false,'disabled','mihomo',NULL),
		($5,0,'2026-01-03',true,repeat('z',8193),'mihomo',NULL)`, id(1), id(2), id(3), id(4), id(5))
	large := strings.Repeat("猫", 100000)
	exec(`INSERT INTO subscription_templates(id,type,name,body) VALUES ($1,'singbox','Default','{}'),($2,'mihomo','Work',$3),
		($4,'singbox','Oversized',repeat('🧊',131073)),($5,'xray-json','Unrelated','fixture-private-unrelated')`, id(10), id(11), large, id(12), id(13))
	p := read()
	if p.DefaultFormat != "singbox" || len(p.Rules) != 4 || !p.Rules[0].Unavailable || p.Rules[0].Pattern != "" ||
		p.Rules[1].ID != id(1) || p.Rules[2].ID != id(2) || p.Rules[3].ID != id(3) || p.Rules[3].Pattern != "(?i)abc" || p.Rules[3].TemplateName == nil || *p.Rules[3].TemplateName != "Work" {
		t.Fatal("enabled, order or pattern projection changed")
	}
	if !p.ExtendedFrames || len(p.Templates) != 3 || p.Templates["xray-json"]["Unrelated"].Body != "fixture-private-unrelated" || p.Templates["singbox"]["Default"].Body != "{}" || !p.Templates["singbox"]["Oversized"].Unavailable || p.Templates["singbox"]["Oversized"].Body != "" || p.Templates["mihomo"]["Work"].Body != large {
		t.Fatal("wrong template scope or fallback")
	}
	opt := &snapshot.FullSettings{RequestPolicy: p}
	s := snapshot.Snapshot{Format: snapshot.FormatVersion, BuiltAt: time.Unix(0, 0), DirectHosts: []snapshot.DirectHost{}, DirectSettings: &snapshot.DirectSettings{Full: opt}}
	fprint := func() string {
		t.Helper()
		sum, err := snapshot.Fingerprint(s)
		if err != nil {
			t.Fatal(err)
		}
		return sum
	}
	first := fprint()
	data, err := snapshot.Encode(s)
	if err != nil {
		t.Fatal(err)
	}
	got, err := snapshot.Decode(bytes.NewReader(data))
	if err != nil || !reflect.DeepEqual(p, got.DirectSettings.Full.RequestPolicy) {
		t.Fatalf("catalog roundtrip: %v", err)
	}
	exec(`UPDATE subscription_templates SET body=body||'!' WHERE id=$1`, id(11))
	opt.RequestPolicy = read()
	if first == fprint() {
		t.Fatal("active template change lost from fingerprint")
	}
	exec(`DELETE FROM subscription_templates WHERE id=$1`, id(10))
	exec(`UPDATE app_settings SET value='"mihomo"' WHERE key='subscriptionDefaultFormat'`) // Accepted as an SRR format, outside DEFAULT_FORMAT_NAMES.
	p = read()
	if _, ok := p.Templates["singbox"]["Default"]; ok || p.DefaultFormat != "plain" {
		t.Fatal("restore or unknown stored default did not fall through")
	}
}

func TestFullHostServerDescriptionProjection(t *testing.T) {
	ctx, tx, exec := projectionTables(t)
	n, p, b, h := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO nodes(id,address,name,status) VALUES ($1,'test.example','Test','online')`, n)
	exec(`INSERT INTO profiles(id,protocol,enabled,config) VALUES ($1,'xray',true,'{}')`, p)
	exec(`INSERT INTO profile_node_bindings(id,profile_id,node_id,enabled,port) VALUES ($1,$2,$3,true,443)`, b, p, n)
	exec(`INSERT INTO hosts(id,binding_id,enabled,is_hidden,remark) VALUES ($1,$2,true,false,'Default')`, h, b)
	check := func(want string, bad bool) {
		t.Helper()
		hosts, err := snapshot.ReadDirectHosts(ctx, tx)
		if err != nil || len(hosts) != 1 {
			t.Fatalf("hosts: %v", err)
		}
		d := hosts[0]
		if d.Full == nil || d.Full.ServerDescription != want || d.Full.DescriptionUnavailable != bad || d.Full.MihomoUnavailable || d.Full.SingboxUnavailable || d.Kind != "vless" {
			t.Fatal("description affected other client formats or operators")
		}
	}
	check("", false)
	v := strings.Repeat("🧊", 200)
	exec(`UPDATE hosts SET server_description=$2 WHERE id=$1`, h, v)
	check(v, false)
	for _, s := range []string{v + "x", " abc\n", "\ufeff ", "a\u2028b"} {
		exec(`UPDATE hosts SET server_description=$2 WHERE id=$1`, h, s)
		check("", true)
	}
	exec(`ALTER TABLE hosts DROP COLUMN server_description`)
	check("", false)
}

func TestOversizedTemplateAllowsIndependentHostRevocation(t *testing.T) {
	const token = "fixture-policy-revocation"
	s := snapshot.Snapshot{
		Format: snapshot.FormatVersion, BuiltAt: time.Unix(0, 0),
		Users: []contract.UserRecord{{ID: "user", TokenSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(token))), Status: "active",
			SquadIDs: []string{"squad"}, Credentials: contract.Credentials{XrayUUID: "fixture"}}},
		Squads: []contract.SquadRecord{{ID: "squad", HostGrant: &contract.SquadHostGrant{ProfileIDs: []string{"profile"}, HostIDs: []string{"host"}}}},
		DirectHosts: []snapshot.DirectHost{{ID: "host", ProfileID: "profile", BindingID: "binding", NodeID: "node", Kind: "vless",
			Link: render.RealityLink{Host: "fixture.example", Port: 443, Name: "test"}}},
		DirectSettings: &snapshot.DirectSettings{Full: &snapshot.FullSettings{RequestPolicy: &snapshot.RequestPolicy{DefaultFormat: "plain",
			Templates: map[string]map[string]snapshot.RequestTemplate{"singbox": {"Single": {ID: "t", Type: "singbox", Name: "Single", Body: strings.Repeat("x", 800000)}}}}}},
	}
	m := mirror.New(kernel.SystemClock{})
	apply := func() string {
		t.Helper()
		revision, err := snapshot.Fingerprint(s)
		if err != nil {
			t.Fatal(err)
		}
		wire, err := snapshot.Encode(s)
		if err != nil {
			t.Fatal(err)
		}
		published, err := snapshot.Decode(bytes.NewReader(wire))
		if err != nil {
			t.Fatal(err)
		}
		if !published.DirectSettings.Full.RequestPolicy.Templates["singbox"]["Single"].Unavailable {
			t.Fatal("oversized frame reported available")
		}
		if err := m.Apply(revision, published, nil); err != nil {
			t.Fatal(err)
		}
		body, err := m.DirectBody(token, "raw")
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	if !strings.HasPrefix(apply(), "vless://") {
		t.Fatal("initial grant not visible")
	}
	s.Users[0].SquadIDs = nil
	if apply() != "" {
		t.Fatal("unrelated revoked grant still issued")
	}
}
