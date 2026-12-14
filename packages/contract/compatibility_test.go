package contract

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

// The workspace test compares today's two Go declarations. These independent
// JSON messages also catch coordinated changes to both copies of the wire types.
// Never regenerate them from current structs.
func roundTrip[T any](t *testing.T, message string) T {
	t.Helper()
	var value T
	if err := json.Unmarshal([]byte(message), &value); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	decode := func(b []byte) any {
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber()
		var data any
		if err := d.Decode(&data); err != nil {
			t.Fatal(err)
		}
		return data
	}
	if !reflect.DeepEqual(decode([]byte(message)), decode(encoded)) {
		t.Fatalf("%T changed the JSON shape or a value", value)
	}
	return value
}

func TestRosterJSONCompatibility(t *testing.T) {
	// Unscoped legacy grants, explicit removals and scoped grants must stay
	// distinguishable even if the agent and panel change together.
	batch := roundTrip[AddUsersRequest](t, `{"users":[
  {"userId":"u1","shortId":"a","username":"legacy","credentials":{}},
  {"userId":"u2","shortId":"b","username":"empty","credentials":{},"inboundIds":[]},
  {"userId":"u3","shortId":"c","username":"scoped","credentials":{
   "xrayUuid":"synthetic","hysteriaPassword":"fixture-hy","naivePassword":"fixture-naive",
   "amneziawgPublicKey":"fixture-key","amneziawgAllowedIp":"192.0.2.1","amneziawgAllowedIp3":"192.0.2.2",
   "tuicUuid":"synthetic-tuic","tuicPassword":"fixture-tuic","anytlsPassword":"fixture-anytls",
   "shadowtlsPassword":"fixture-shadowtls"
  },"inboundIds":["binding-a"]}
 ]}`)
	if len(batch.Users) != 3 || batch.Users[0].InboundIDs != nil {
		t.Fatal("legacy roster scope changed")
	}
	empty := batch.Users[1].InboundIDs
	if empty == nil || *empty == nil || len(*empty) != 0 {
		t.Fatal("removal lost its explicit empty scope")
	}
	scoped := batch.Users[2]
	if scoped.InboundIDs == nil || len(*scoped.InboundIDs) != 1 || (*scoped.InboundIDs)[0] != "binding-a" ||
		scoped.Credentials.AmneziaWGAllowedIP != "192.0.2.1" || scoped.Credentials.AmneziaWGAllowedIP3 != "192.0.2.2" {
		t.Fatal("scoped roster or generation-specific addresses changed")
	}
}

func TestApplyInboundsJSONCompatibility(t *testing.T) {
	legacy := roundTrip[ApplyInboundsRequest](t, `{"inbounds":[{"id":"binding-a","name":"entry","protocol":"xray","port":443,"config":{}}]}`)
	if legacy.Chain != nil || legacy.Geo != nil || legacy.Cascade != nil || legacy.Policy != nil || legacy.Dns != nil ||
		len(legacy.Inbounds) != 1 || legacy.Inbounds[0].Protocol != ProtocolXray || legacy.Inbounds[0].Engine != "" {
		t.Fatal("legacy push no longer decodes with absent extensions")
	}
	request := roundTrip[ApplyInboundsRequest](t, `{
  "inbounds":[{"id":"binding-b","name":"entry","protocol":"tuic","engine":"singbox","port":443,"config":{"counter":9007199254740993}}],
  "policy":{"rules":[{"match":{"domain":["example.test"]},"action":{"kind":"direct"}}]},
  "dns":{"servers":[{"address":"192.0.2.53","skipFallback":true}],"queryStrategy":"UseIP","disableCache":true},
  "cascade":{"engine":"xray","fragments":{"inbounds":[]}},
  "chain":{"engine":"sing-box","config":{"outbounds":[]},"socks":[{"tag":1,"port":1234}],"socksPassword":"fixture",
   "userCore":{"engine":"amneziawg","tproxy":{"port":21001,"mark":1},"tproxy3":{"port":21002,"mark":2}},
   "tunnels":[{"iface":"fixture","conf":"synthetic","listenPort":1235}],
   "linkIngress":[{"port":24000,"transports":["tcp"],"allowFrom":["192.0.2.1"]}]},
  "geo":{"version":"fixture","files":[{"name":"geosite.dat","sha256":"synthetic","size":9007199254740993,"reader":"xray"}]}
 }`)
	if request.Cascade == nil || request.Chain == nil || request.Geo == nil || len(request.Geo.Files) != 1 ||
		request.Geo.Files[0].Size != 9007199254740993 || request.Inbounds[0].Engine != EngineSingbox {
		t.Fatal("mixed-version push lost cascade, chain, engine or geo metadata")
	}
	roundTrip[NodePolicy](t, string(request.Policy))
	roundTrip[DnsCfg](t, string(request.Dns))
}
