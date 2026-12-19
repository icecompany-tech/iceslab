package snapshot_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
)

func TestHysteriaProjectionEnginesAndPinRotation(t *testing.T) {
	ctx, tx, exec := projectionTables(t)
	node, profile, binding, host := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO nodes(id,name,address,country_code,status,hysteria_tls) VALUES
		($1,'Node','[2001:db8::5]:51000','DE','online',
		'{"certPem":"fixture-cert-not-exported","keyPem":"fixture-key-not-exported","host":"2001:db8::5","certSha256":"first","createdAt":"fixture"}')`, node)
	exec(`INSERT INTO profiles(id,protocol,engine,enabled,config) VALUES
		($1,'hysteria',NULL,true,'{"brutalUpMbps":20,"brutalDownMbps":40,"obfsPassword":"client-fixture","portHoppingStart":8000,"portHoppingEnd":8010}')`, profile)
	exec(`INSERT INTO profile_node_bindings(id,profile_id,node_id,enabled,port,public_host,public_port,overrides) VALUES
		($1,$2,$3,true,443,'binding.example',500,'{"brutalUpMbps":30}')`, binding, profile, node)
	exec(`INSERT INTO hosts(id,binding_id,remark,enabled,address_override,port_override,is_hidden,sni_override,allow_insecure) VALUES
		($1,$2,'Entry',true,'front.example',9443,false,'unused.example',true)`, host, binding)
	get := func() snapshot.DirectHost {
		t.Helper()
		rows, err := snapshot.ReadDirectHosts(ctx, tx)
		if err != nil || len(rows) != 1 {
			t.Fatalf("projection count %d: %v", len(rows), err)
		}
		h := rows[0]
		if h.Hysteria == nil || h.Kind != "unsupported" {
			t.Fatal("missing HY2 or changed v1 marker")
		}
		wire, err := json.Marshal(h)
		if err != nil || bytes.Contains(wire, []byte("not-exported")) || bytes.Contains(wire, []byte("unused.example")) {
			t.Fatal("unexpected value in HY2 projection")
		}
		return h
	}
	check := func(pin, obfs string) {
		t.Helper()
		h := get()
		if h.Hysteria.PinSHA256 != pin || h.Hysteria.ObfsPassword != obfs {
			t.Fatal("wrong TLS or engine options")
		}
	}
	h := get()
	if h.Link.Host != "front.example" || h.Link.Port != 9443 || h.Link.Name != "🇩🇪 Entry" || h.Hysteria.UpMbps != "40" || h.Hysteria.DownMbps != "30" || h.Hysteria.PortRange != "8000-8010" {
		t.Fatal("wrong address, bandwidth or port range")
	}
	check("first", "client-fixture")
	exec(`UPDATE nodes SET hysteria_tls=jsonb_set(hysteria_tls,'{certSha256}','"second"') WHERE id=$1`, node)
	check("second", "client-fixture")
	exec(`UPDATE profiles SET engine='singbox' WHERE id=$1`, profile)
	check("second", "client-fixture")
	exec(`UPDATE profiles SET engine='xray' WHERE id=$1`, profile)
	check("", "")
	exec(`UPDATE profiles SET engine='hysteria' WHERE id=$1`, profile)
	exec(`UPDATE nodes SET address='sub.example:443',hysteria_tls=jsonb_set(hysteria_tls,'{host}','"sub.example"') WHERE id=$1`, node)
	check("", "client-fixture") // Even a matching stored pair is unused on ACME names.
	exec(`UPDATE nodes SET address='PRIVATE:443' WHERE id=$1`, node)
	check("", "client-fixture")
	exec(`UPDATE nodes SET hysteria_tls=jsonb_set(hysteria_tls,'{host}','"private"') WHERE id=$1`, node)
	check("second", "client-fixture") // Matching single-label SAN.
	// A dot in an invalid IPv6 zone takes the name down the ACME path.
	for _, tc := range []struct{ zone, pin string }{{"vlan_1.5", ""}, {"vlan-1.5", "second"}} {
		bare := "fe80::1%" + tc.zone
		exec(`UPDATE nodes SET address=$2,hysteria_tls=jsonb_set(hysteria_tls,'{host}',to_jsonb($3::text)) WHERE id=$1`, node, "["+bare+"]:1337", bare)
		check(tc.pin, "client-fixture")
	}
	exec(`UPDATE nodes SET hysteria_tls=hysteria_tls-'keyPem' WHERE id=$1`, node)
	check("", "client-fixture")
	exec(`UPDATE profile_node_bindings SET overrides='{"brutalDownMbps":null,"brutalUpMbps":0,"obfsPassword":null,"portHoppingEnd":"8010"}' WHERE id=$1`, binding)
	h = get()
	if h.Hysteria.UpMbps != "" || h.Hysteria.DownMbps != "" || h.Hysteria.PortRange != "" || h.Hysteria.ObfsPassword != "" {
		t.Fatal("null override, zero claim or nonnumeric range leaked into URI")
	}
	exec(`UPDATE profile_node_bindings SET overrides='null' WHERE id=$1`, binding)
	h = get()
	if h.Hysteria.UpMbps != "40" || h.Hysteria.DownMbps != "20" {
		t.Fatal("JSON null overrides shadowed base profile")
	}
}
