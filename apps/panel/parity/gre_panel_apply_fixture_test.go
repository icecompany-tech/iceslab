package parity

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/chainconfig"
)

func syntheticGREServerUserFixture() string {
	server := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x00}, 32))
	user := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x01}, 32))
	return server + ":" + user
}

// TestGREPanelApplyFixture records the exact two-end synthetic drawings that
// the Panel Apply path hands to NODE. It deliberately uses the real renderer;
// no node, kernel interface, external address, or service is started here.
func TestGREPanelApplyFixture(t *testing.T) {
	cred := chainconfig.LinkCred{Protocol: "shadowsocks", Port: 27003, Method: "2022-blake3-aes-256-gcm", Psk: syntheticGREServerUserFixture()}
	entry, err := chainconfig.Render(chainconfig.Input{
		Role: "entry", GRE: true, SocksPassword: "synthetic-socks", DirectionTags: []int{1},
		Out: []chainconfig.LegOut{{Tag: 1, Host: "172.23.197.2", Cred: cred, Via: "gre-l3", Source: "172.23.197.1"}},
	})
	if err != nil {
		t.Fatalf("entry drawing: %v", err)
	}
	exit, err := chainconfig.Render(chainconfig.Input{
		Role: "exit", GRE: true,
		In: &chainconfig.LegIn{GRE: true, Cred: cred, Listen: []string{"172.23.197.2"}, Clients: []chainconfig.LegClient{{Tag: 1}}},
	})
	if err != nil {
		t.Fatalf("exit drawing: %v", err)
	}
	for name, drawing := range map[string]chainconfig.Obj{"entry": entry, "exit": exit} {
		raw, err := json.Marshal(drawing)
		if err != nil {
			t.Fatalf("%s fixture marshal: %v", name, err)
		}
		if len(raw) == 0 || string(raw) == "null" {
			t.Fatalf("%s fixture is empty", name)
		}
		fixture, err := os.ReadFile("testdata/gre-r1-panel-apply/" + name + ".json")
		if err != nil {
			t.Fatalf("%s fixture read: %v", name, err)
		}
		var got, want map[string]any
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("%s rendered JSON: %v", name, err)
		}
		if err := json.Unmarshal(fixture, &want); err != nil {
			t.Fatalf("%s checked-in fixture: %v", name, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s checked-in fixture differs from renderer", name)
		}
	}
	if entry["route"].(chainconfig.Obj)["final"] != "out-d1" || exit["route"].(chainconfig.Obj)["final"] != "direct" {
		t.Fatal("fixture route finals do not describe the two GRE ends")
	}
	materialEntry := map[string]any{"linkId": "12111111-1111-4111-8111-111111111111", "revision": "7", "iface": "gre-l3", "localOuter": "198.51.100.2", "remoteOuter": "198.51.100.3", "localInnerCidr": "172.23.197.1/32", "remoteInner": "172.23.197.2", "mtu": float64(1400)}
	materialExit := map[string]any{"linkId": "12111111-1111-4111-8111-111111111111", "revision": "7", "iface": "gre-l3", "localOuter": "198.51.100.3", "remoteOuter": "198.51.100.2", "localInnerCidr": "172.23.197.2/32", "remoteInner": "172.23.197.1", "mtu": float64(1400)}
	for name, drawing := range map[string]chainconfig.Obj{"entry": entry, "exit": exit} {
		material := materialEntry
		if name == "exit" {
			material = materialExit
		}
		dto := map[string]any{"inbounds": []any{}, "chain": map[string]any{"engine": "singbox", "config": drawing, "socks": []any{}, "socksPassword": "synthetic-socks", "greTunnels": []any{material}}}
		wantRaw, err := os.ReadFile(filepath.Join("..", "..", "node", "internal", "server", "testdata", "gre-panel-"+name+".json"))
		if err != nil {
			t.Fatalf("%s NODE DTO fixture read: %v", name, err)
		}
		var got, want map[string]any
		gotRaw, err := json.Marshal(dto)
		if err != nil {
			t.Fatalf("%s DTO marshal: %v", name, err)
		}
		if err := json.Unmarshal(gotRaw, &got); err != nil {
			t.Fatalf("%s DTO decode: %v", name, err)
		}
		if err := json.Unmarshal(wantRaw, &want); err != nil {
			t.Fatalf("%s NODE DTO decode: %v", name, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s renderer output is incompatible with NODE DTO fixture", name)
		}
	}
}
