package snapshot_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
)

func TestAdditionalClientProjection(t *testing.T) {
	ctx, tx, exec := projectionTables(t)
	n, p, b, h := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	c, position, direction, outbound := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO nodes(id,name,address,country_code,status) VALUES ($1,'Test','[2001:db8::1]:8443','DE','online')`, n)
	exec(`INSERT INTO profiles(id,protocol,enabled,config) VALUES ($1,'xray',true,'{}')`, p)
	exec(`INSERT INTO profile_node_bindings(id,profile_id,node_id,enabled,port,public_port,public_host) VALUES ($1,$2,$3,true,8443,443,'binding.example')`, b, p, n)
	exec(`INSERT INTO hosts(id,binding_id,remark,enabled,is_hidden,disable_for_formats,allow_insecure) VALUES ($1,$2,'Default',true,true,ARRAY['plain'],true)`, h, b)
	exec(`INSERT INTO cascades(id,name,mode,enabled,hide_hops_from_sub,auto_profile) VALUES ($1,'Multi','chain',true,true,true)`, c)
	exec(`INSERT INTO cascade_positions(id,cascade_id,position,entry_protocol) VALUES ($1,$2,0,'xray')`, position, c)
	exec(`INSERT INTO cascade_position_nodes(position_id,node_id) VALUES ($1,$2)`, position, n)
	exec(`INSERT INTO named_outbounds(id,name,country_code) VALUES ($1,'Exit','NL')`, outbound)
	exec(`INSERT INTO cascade_directions(id,cascade_id,tag,outbound_id) VALUES ($1,$2,1,$3)`, direction, c, outbound)
	profile := func(protocol, config string) {
		t.Helper()
		exec(`UPDATE profiles SET protocol=$2,config=$3::jsonb WHERE id=$1`, p, protocol, config)
	}
	opts := func(kind string) snapshot.DirectHost {
		t.Helper()
		rows, err := snapshot.ReadDirectHosts(ctx, tx)
		if err != nil || len(rows) != 1 {
			t.Fatalf("unexpected host count %d: %v", len(rows), err)
		}
		host := rows[0]
		if host.Kind != "unsupported" || host.CascadeID != "" || host.Shadowsocks != nil || host.Hysteria != nil || !host.Hidden || !host.PlainDisabled || host.RawDisabled {
			t.Fatal("wrong compatibility marker or visibility")
		}
		if kind == "" {
			if host.Extra != nil {
				t.Fatal("invalid projection still enabled")
			}
		} else if host.Extra == nil || host.Extra.Kind != kind || host.Link.Port != 443 || host.Link.Name != "🇩🇪 Test" {
			t.Fatalf("wrong projection for %s", kind)
		}
		data, err := json.Marshal(host)
		if err != nil {
			t.Fatalf("marshal %q projection: %v", kind, err)
		}
		if bytes.Contains(data, []byte("fixture-private")) {
			t.Fatalf("server-only fixture field included for %q", kind)
		}
		if len(data) > 65536 {
			t.Fatalf("oversized projection for %q: %d bytes", kind, len(data))
		}
		return host
	}
	profile("xray", `{"subprotocol":"vmess","network":"xhttp","security":"reality","realityPublicKey":"fixture-client-publickey","realityShortIds":["fixture-client-shortid"],"flow":"fixture-client-flow","realityPrivateKey":"fixture-private","xhttpMode":"","path":"/default"}`)
	exec(`UPDATE profile_node_bindings SET overrides='{"path":"/binding","host":"origin.example"}' WHERE id=$1`, b)
	exec(`UPDATE hosts SET security_layer='tls',sni_override='tls.example',host_header_override='host.example',alpn=ARRAY['h2'] WHERE id=$1`, h)
	vm := opts("vmess")
	if vm.Full == nil {
		t.Fatal("missing VMess full subscription projection")
	}
	fields := snapshot.PublicJSONFields(vm.Full.PublicJSON)
	if string(fields["publicKey"]) != `"fixture-client-publickey"` || string(fields["shortId"]) != `"fixture-client-shortid"` || string(fields["flow"]) != `"fixture-client-flow"` {
		t.Fatal("VMess public JSON lost client metadata from the inbound")
	}
	if vm.Link.PublicKey != "" || vm.Link.ShortID != "" || vm.Link.Flow != nil {
		t.Fatal("VMess share link acquired REALITY-only fields")
	}
	if !vm.Full.VMessAllowInsecure || vm.Link.AllowInsecure {
		t.Fatal("VMess insecure flag must be available to full formats only")
	}
	if vm.Extra.EntryCascadeID != c.String() || vm.Extra.XHTTPMode == nil || *vm.Extra.XHTTPMode != "" || vm.Link.Path != "/binding" || vm.Link.HostHeader != "host.example" || vm.Link.SNI != "tls.example" || vm.Link.SecurityLayer != "tls" || len(vm.Link.ALPN) != 1 || vm.Link.AllowInsecure {
		t.Fatal("VMess transport/route/host override mismatch")
	}
	exec(`UPDATE hosts SET security_layer='none' WHERE id=$1`, h)
	plainVMess := opts("vmess")
	if plainVMess.Link.SecurityLayer != "none" || len(plainVMess.Link.ALPN) != 0 || len(plainVMess.Full.VMessALPN) != 1 || plainVMess.Full.VMessALPN[0] != "h2" {
		t.Fatal("Mihomo ALPN on VMess without TLS leaked into the link projection or was lost")
	}
	for _, values := range []string{"ARRAY['h2',NULL]", "ARRAY[repeat('x',8193)]", "ARRAY[['h2','http/1.1']]"} {
		exec(`UPDATE hosts SET alpn=`+values+` WHERE id=$1`, h)
		bad := opts("vmess")
		if !bad.Full.MihomoUnavailable || bad.Full.SingboxUnavailable || len(bad.Link.ALPN) != 0 {
			t.Fatal("malformed ALPN affected other formats")
		}
	}
	exec(`UPDATE hosts SET security_layer='tls', alpn=ARRAY['h2'] WHERE id=$1`, h)
	plans, err := snapshot.ReadCascadeRecords(ctx, tx, []snapshot.DirectHost{vm})
	if err != nil || len(plans) != 2 || plans[0].CascadeID != c.String() || plans[1].Tag != 1 {
		t.Fatal("VMess-only cascade missing")
	}
	exec(`UPDATE profiles SET config=config - 'xhttpMode' WHERE id=$1`, p)
	if opts("vmess").Extra.XHTTPMode != nil {
		t.Fatal("missing mode differs from explicit empty")
	}
	exec(`UPDATE profile_node_bindings SET overrides=jsonb_build_object('path',repeat('x',1048577)) WHERE id=$1`, b)
	opts("")
	for _, proto := range []string{"socks", "http"} {
		profile("xray", `{"subprotocol":"`+proto+`","realityPublicKey":"fixture-unused-xray-key","realityShortIds":["fixture-unused-xray-id"],"flow":"fixture-unused-xray-flow","tlsServerName":{"ignored":"fixture-private"}}`)
		proxy := opts(proto)
		if proxy.Full == nil {
			t.Fatal("missing proxy projection")
		}
		fields := snapshot.PublicJSONFields(proxy.Full.PublicJSON)
		if fields == nil || fields["publicKey"] != nil || fields["shortId"] != nil || fields["flow"] != nil || fields["path"] != nil {
			t.Fatalf("irrelevant transport configuration affected %s public metadata", proto)
		}
		if proxy.Extra.EntryCascadeID != "" {
			t.Fatal("login proxy entered cascade")
		}
	}
	profile("xray", `{"subprotocol":"unknown"}`)
	opts("skip")
	profile("naive", `{"hostname":"tls.example","tlsEmail":"fixture-private"}`)
	if opts("naive").Link.Host != "tls.example" {
		t.Fatal("naive TLS host lost")
	}
	exec(`UPDATE hosts SET address_override='front.example' WHERE id=$1`, h)
	exec(`UPDATE profiles SET config=jsonb_build_object('hostname',repeat('x',1048577)) WHERE id=$1`, p)
	if opts("naive").Link.Host != "front.example" {
		t.Fatal("explicit Naive address lost")
	}
	exec(`UPDATE hosts SET address_override=NULL WHERE id=$1`, h)
	opts("")
	profile("naive", `{"hostname":""}`)
	if opts("naive").Link.Host != "binding.example" {
		t.Fatal("binding fallback lost")
	}
	profile("tuic", `{"serverName":"","congestionControl":null}`)
	tu := opts("tuic")
	if tu.Extra.ServerName != "www.bing.com" || tu.Extra.CongestionControl != "bbr" {
		t.Fatal("TUIC defaults lost")
	}
	profile("anytls", `{"serverName":"sni.example","congestionControl":{"ignored":"fixture-private"}}`)
	if opts("anytls").Extra.ServerName != "sni.example" {
		t.Fatal("AnyTLS SNI lost")
	}
	profile("anytls", `{"serverName":{"unexpected":"fixture-private"}}`)
	opts("")
	profile("mieru", `{"mtu":1600.0}`)
	if opts("mieru").Extra.MTU != 1600 {
		t.Fatal("legacy integer MTU lost")
	}
	profile("mtproto", `{"domain":"front.example"}`)
	mt := opts("mtproto")
	if mt.BindingID != b.String() || mt.Extra.Domain != "front.example" {
		t.Fatal("MTProto binding identity or domain lost")
	}
	profile("shadowtls", `{"ssPassword":"client-inner","handshake":"front.example","unrelated":"fixture-private"}`)
	opts("shadowtls")
	exec(`UPDATE cascade_positions SET entry_protocol='amneziawg' WHERE id=$1`, position)
	profile("amneziawg", `{"subnet":"10.66.66.0/24"}`)
	if opts("skip").ChainGate != c.String() {
		t.Fatal("broken AWG bypassed chain exposure")
	}
	profile("amneziawg", `{"subnet":"10.66.66.0/24","obfuscation":{},"serverPrivateKey":"fixture-private"}`)
	opts("amneziawg")
	exec(`UPDATE profiles SET awg_protocol=3 WHERE id=$1`, p)
	if pending := opts("awg-pending"); !pending.Extra.AWG3 || pending.ChainGate != c.String() {
		t.Fatal("pending AWG 3.1 lost its generation or cascade name")
	}
	exec(`UPDATE nodes SET awg3_geometry='null'::jsonb WHERE id=$1`, n)
	opts("skip")
	exec(`UPDATE nodes SET awg3_geometry='{"headerProtectionKey":"fixture-private"}' WHERE id=$1`, n)
	awg := opts("amneziawg")
	if !awg.Extra.AWG3 || awg.ChainGate != c.String() {
		t.Fatal("ready AWG 3.1 lost chain gate or naming flag")
	}
	if awg.AWG != nil {
		t.Fatal("malformed tunnel geometry should only retain raw readiness")
	}
	exec(`UPDATE nodes SET awg3_geometry='{"headerProtectionKey":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=","mtu":1400,"serverOnly":"fixture-private"}' WHERE id=$1`, n)
	awg = opts("amneziawg")
	if awg.AWG == nil || !awg.AWG.GeometryHasExtra || !bytes.Contains(awg.AWG.Geometry3, []byte("1400")) {
		t.Fatal("client geometry or extension marker missing")
	}
	exec(`UPDATE profile_node_bindings SET overrides='{"obfuscation":{"jc":{"bad":"fixture-private"}}}' WHERE id=$1`, b)
	if opts("amneziawg").AWG != nil {
		t.Fatal("nested private input projected as a client property")
	}
	exec(`UPDATE profile_node_bindings SET overrides='{}' WHERE id=$1`, b)
	for _, subnet := range []string{"010.066.066.000/24", "10.0.0.0/08", "255.255.255.255/30"} {
		profile("amneziawg", `{"subnet":"`+subnet+`","obfuscation":{}}`)
		opts("amneziawg")
	}
	for _, subnet := range []string{"10.66.66.0/32", "10.0.0.0/07", "256.0.0.1/24"} {
		profile("amneziawg", `{"subnet":"`+subnet+`","obfuscation":{}}`)
		opts("awg-pending")
	}
	// An oversized dynamic client field stays local to its candidate. The
	// catalog remains decodable, including after the last host is disabled.
	profile("tuic", `{"serverName":"`+strings.Repeat("x", 1<<20)+`"}`)
	opts("")
	exec(`UPDATE hosts SET enabled=false WHERE id=$1`, h)
	if hosts, err := snapshot.ReadDirectHosts(ctx, tx); err != nil || len(hosts) != 0 {
		t.Fatal("disabled host retained")
	}
}
