package snapshot_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/jackc/pgx/v5"
)

func fullConfigTables(exec func(string, ...any)) {
	for _, name := range []string{"subscription_response_rules", "subscription_templates", "routing_presets", "users", "groups", "group_members", "geo_sets"} {
		table := pgx.Identifier{name}.Sanitize()
		exec("CREATE TEMP TABLE " + table + " AS SELECT * FROM public." + table + " WITH NO DATA")
	}
}

func TestAssignedFullConfigSettings(t *testing.T) {
	ctx, tx, exec := projectionTables(t)
	fullConfigTables(exec)
	u, g, p, other := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	read := func() *snapshot.FullSettings {
		t.Helper()
		got, err := snapshot.ReadDirectSettings(ctx, tx)
		if err != nil || got.Full == nil {
			t.Fatalf("full settings: %v", err)
		}
		return got.Full
	}
	exec(`INSERT INTO app_settings(key,value) VALUES ('subscriptionRoutingPreset','"cn-split"'),('subscriptionCustomDomainLists','{"proxy":[" z ","z","",3],"direct":"bad","block":["a","a"],"EXTRA":"fixture-private"}')`)
	exec(`INSERT INTO subscription_templates(id,type,name,body) VALUES (gen_random_uuid(),'mihomo','Default','fixture-private-template'),(gen_random_uuid(),'singbox','Other','fixture-private-template')`)
	exec(`INSERT INTO users(id) VALUES ($1)`, u)
	exec(`INSERT INTO groups(id,custom_routing_preset_id) VALUES ($1,$2)`, g, p)
	exec(`INSERT INTO group_members(group_id,user_id) VALUES ($1,$2)`, g, u)
	exec(`INSERT INTO routing_presets(id,rules) VALUES ($1,'[{"action":"direct","match":["a","a"],"note":"fixture-private"}]'),($2,'[]')`, p, other)
	s := read()
	want := []render.DeviceRouteRule{{Match: []string{"a", "a"}, Action: "direct"}}
	if s.RoutingPreset != "cn-split" || s.SingboxDefaultOverride || !s.MihomoDefaultOverride || s.MihomoUnavailable ||
		!reflect.DeepEqual(s.DomainLists.Proxy, []string{" z ", "z"}) || !reflect.DeepEqual(s.DomainLists.Block, []string{"a", "a"}) ||
		len(s.DomainLists.Direct) != 0 || len(s.OwnPresets) != 1 || !reflect.DeepEqual(s.OwnPresets[p.String()], want) {
		t.Fatal("wrong preset, domain projection or default frame")
	}
	data, err := json.Marshal(s)
	if err != nil || bytes.Contains(data, []byte("fixture-private")) {
		t.Fatal("private fields leaked in settings")
	}
	const slug = "rs-00112233445566778899aabbcc"
	exec(`UPDATE routing_presets SET rules=jsonb_build_array(jsonb_build_object('action','proxy','match',jsonb_build_array('a',$2::text,'a'))) WHERE id=$1`, p, "ext:"+slug+":list")
	// The earlier schema has no rule_entries: a referenced missing list only
	// makes its own preset unavailable on that schema.
	s = read()
	if len(s.OwnPresets) != 0 || s.OwnPresetListFailures[p.String()] != snapshot.PresetListMissing {
		t.Fatal("dangling list was not classified as missing")
	}
	exec(`ALTER TABLE geo_sets ADD COLUMN IF NOT EXISTS rule_name text, ADD COLUMN IF NOT EXISTS rule_entries text[]`)
	exec(`INSERT INTO geo_sets(name,kind,rule_name,rule_entries,url) VALUES ($1,'geosite','label',ARRAY['b','a','b','c'],'fixture-private')`, slug)
	s = read()
	if len(s.OwnPresetListFailures) != 0 || !reflect.DeepEqual(s.OwnPresets[p.String()], []render.DeviceRouteRule{{Match: []string{"a", "b", "c"}, Action: "proxy"}}) {
		t.Fatal("wrong expansion or per-rule de-duplication")
	}
	exec(`UPDATE geo_sets SET rule_entries=ARRAY(
		SELECT 'domain:' || i::text || '.' || repeat('a',52) || '.' || repeat('b',52) || '.example'
		  FROM generate_series(1,8192) i ORDER BY i)`)
	exec(`UPDATE app_settings SET value=jsonb_build_object(
		'block',array_fill(repeat('雪',253),ARRAY[500]),'proxy',array_fill(repeat('雪',253),ARRAY[500]),'direct',array_fill(repeat('雪',253),ARRAY[500]))
		WHERE key='subscriptionCustomDomainLists'`)
	s = read()
	large := s.OwnPresets[p.String()]
	if len(large) != 1 || len(large[0].Match) != 8193 || s.MihomoUnavailable || len(s.DomainLists.Direct) != 500 || len(s.DomainLists.Proxy) != 500 || len(s.DomainLists.Block) != 500 {
		t.Fatal("a valid multi-record preset or domain list was dropped at the old wire-record limit")
	}
	exec(`UPDATE users SET custom_routing_preset_id=$2 WHERE id=$1`, u, other)
	exec(`UPDATE geo_sets SET rule_entries=array_fill('entry'::text, ARRAY[65537])`)
	s = read()
	if _, found := s.OwnPresets[p.String()]; found || s.OwnPresetListFailures[p.String()] != snapshot.PresetListTooLarge {
		t.Fatal("overlimit input was not classified")
	}
	// One list fits the input limit, but the same entries count again in a
	// second rule when producing the client configuration.
	exec("UPDATE geo_sets SET rule_entries=ARRAY(SELECT 'domain:' || i FROM generate_series(1,32769) i)")
	exec("UPDATE routing_presets SET rules=rules || rules WHERE id=$1", p)
	s = read()
	if _, found := s.OwnPresets[p.String()]; found || s.OwnPresetListFailures[p.String()] != snapshot.PresetListTooLarge {
		t.Fatal("overlimit output was not classified")
	}
	exec("UPDATE geo_sets SET rule_entries=ARRAY[repeat('x',33554433)]")
	if read().OwnPresetListFailures[p.String()] != snapshot.PresetListTooLarge {
		t.Fatal("SQL-elided input was not classified")
	}
	if own, found := s.OwnPresets[other.String()]; !found || own == nil || len(own) != 0 {
		t.Fatal("empty independent own preset missing")
	}
	exec(`UPDATE app_settings SET value=jsonb_build_object('block',jsonb_build_array(repeat('x',4300000))) WHERE key='subscriptionCustomDomainLists'`)
	s = read()
	if !s.MihomoUnavailable || len(s.DomainLists.Block) != 0 || len(s.OwnPresets) != 1 {
		t.Fatal("oversized legacy domain list affected unrelated material")
	}
	exec(`DELETE FROM subscription_templates WHERE type='mihomo' AND name='Default'`)
	if read().MihomoDefaultOverride {
		t.Fatal("restoring built-in Default did not clear override flag")
	}
	exec(`UPDATE users SET deleted_at=now() WHERE id=$1`, u)
	s = read()
	if len(s.OwnPresets) != 0 || len(s.OwnPresetListFailures) != 0 {
		t.Fatal("archived subscriber kept an unused assignment")
	}
}

func TestFullConfigHostCertificateAndShadowTLS(t *testing.T) {
	ctx, tx, exec := projectionTables(t)
	n, p, b, h := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Unix(0, 0), NotAfter: time.Unix(2, 0)}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	pubPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	exec(`INSERT INTO nodes(id,address,name,status,hysteria_tls) VALUES ($1,'192.0.2.7:443','Test','online',jsonb_build_object('certPem',$2::text,'host','192.0.2.7','certSha256','sha','keyPem','fixture-private-key','createdAt','date'))`, n, pubPEM)
	exec(`INSERT INTO profiles(id,protocol,enabled,config) VALUES ($1,'hysteria',true,'{"brutalDownMbps":"37","brutalUpMbps":28,"obfsPassword":true,"portHoppingStart":5000,"portHoppingEnd":5001}')`, p)
	exec(`INSERT INTO profile_node_bindings(id,profile_id,node_id,enabled,port) VALUES ($1,$2,$3,true,443)`, b, p, n)
	exec(`INSERT INTO hosts(id,binding_id,enabled,is_hidden,remark,disable_for_formats,allow_insecure) VALUES ($1,$2,true,false,'Default',ARRAY['clash',NULL],true)`, h, b)
	read := func() snapshot.DirectHost {
		t.Helper()
		rows, err := snapshot.ReadDirectHosts(ctx, tx)
		if err != nil || len(rows) != 1 {
			t.Fatalf("hosts: %v", err)
		}
		return rows[0]
	}
	d := read()
	f := d.Full
	if f == nil || f.SingboxDisabled || !f.MihomoDisabled || f.SingboxUnavailable || f.HysteriaTLSName != "192.0.2.7" || f.HysteriaCertPEM != pubPEM || string(f.HysteriaUpMbps) != `"37"` || string(f.HysteriaDownMbps) != "28" || string(f.HysteriaObfsPassword) != "true" || f.HysteriaPortStart != "5000" || f.HysteriaPortEnd != "5001" {
		t.Fatal("incomplete native public certificate or client fields")
	}
	data, err := json.Marshal(d)
	if err != nil || bytes.Contains(data, []byte("fixture-private")) {
		t.Fatal("private node material in projection")
	}
	exec(`UPDATE nodes SET hysteria_tls=jsonb_set(hysteria_tls,'{certPem}',to_jsonb($2::text)) WHERE id=$1`, n, pubPEM+"-----BEGIN PRIVATE KEY-----\nfixture-private\n-----END PRIVATE KEY-----")
	d = read()
	if !d.Full.SingboxUnavailable || d.Full.MihomoUnavailable || d.Full.HysteriaCertPEM != "" || d.Hysteria.PinSHA256 != "sha" ||
		d.Full.HysteriaTLSName != "192.0.2.7" || d.Full.HysteriaXrayUpMbps != "" || d.Full.HysteriaXrayDownMbps != "28" {
		t.Fatal("legacy malformed certificate affected another format")
	}
	exec(`UPDATE hosts SET disable_for_formats=ARRAY['stash','xrayjson-array'] WHERE id=$1`, h)
	exec(`UPDATE profiles SET config='{"brutalDownMbps":0,"brutalUpMbps":0}' WHERE id=$1`, p)
	f = read().Full
	if !f.ExtendedFormats || !f.StashDisabled || !f.XrayJSONArrayDisabled || f.ClashLegacyDisabled || f.XrayJSONDisabled || f.MihomoDisabled || f.HysteriaXrayDownMbps != "" || f.HysteriaXrayUpMbps != "" {
		t.Fatal("format gates or falsey bandwidth claims changed")
	}
	exec(`UPDATE hosts SET disable_for_formats=ARRAY['clash-legacy','xrayjson'] WHERE id=$1`, h)
	f = read().Full
	if !f.ClashLegacyDisabled || !f.XrayJSONDisabled || f.StashDisabled || f.XrayJSONArrayDisabled || f.MihomoDisabled {
		t.Fatal("distinct formats collapsed")
	}
	exec(`UPDATE profiles SET protocol='shadowtls',config='{"ssPassword":"client-inner","unrelated":"fixture-private"}' WHERE id=$1`, p)
	exec(`UPDATE hosts SET disable_for_formats=ARRAY['singbox'] WHERE id=$1`, h)
	f = read().Full
	if f.ShadowTLS == nil || f.ShadowTLS.Password != "client-inner" || f.ShadowTLS.Handshake != "www.microsoft.com" || f.ShadowTLS.Method != "2022-blake3-aes-128-gcm" || !f.SingboxDisabled || f.MihomoDisabled {
		t.Fatal("wrong ShadowTLS client projection")
	}
	exec(`UPDATE profile_node_bindings SET overrides=jsonb_build_object('ssPassword',$2::text) WHERE id=$1`, b, strings.Repeat("x", 1<<20))
	d = read()
	if d.Extra.Kind != "shadowtls" || !d.Full.SingboxUnavailable || !d.Full.MihomoUnavailable || d.Full.ShadowTLS != nil {
		t.Fatal("oversized full config changed the link-list projection")
	}
}
