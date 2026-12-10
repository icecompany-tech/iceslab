package nodeinput

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func body(extra string) []byte { return []byte(`{"name":"n-1","address":"node.example"` + extra + "}") }
func TestCreate(t *testing.T) {
	v, e := Parse(body(""))
	if e != nil || v.ConsumptionMultiplier != 1 || v.IntendedEngines != nil || v.CoreRecipes != nil {
		t.Fatal(v, e)
	}
	v, e = Parse(body(`,"intendedEngines":[],"protocol":"tuic","countryCode":null,"maxUsers":1e3,"domain":null,"regionId":null,"consumptionMultiplier":0,"coreRecipes":{},"NAME":"wrong","hardening":{"sshAllowlist":["2001:db8::1/64","192.0.2.0/24"]},"dns":{"servers":[{"address":"x","unknown":1}],"unknown":1}`))
	if e != nil {
		t.Fatal(e)
	}
	if v.IntendedEngines == nil || v.CoreRecipes == nil || *v.MaxUsers != 1000 || v.Name != "n-1" || v.ConsumptionMultiplier != 0 || v.DNS.Servers[0].Domains == nil || v.DNS.Servers[0].ExpectIPs == nil || v.DNS.Servers[0].SkipFallback {
		t.Fatal(v)
	}
}
func TestReject(t *testing.T) {
	for _, tc := range []struct {
		extra string
		path  []any
	}{
		{`,"intendedEngines":["xray","xray"]`, []any{"intendedEngines"}}, {`,"protocol":null`, []any{"protocol"}}, {`,"address":"a.b:65536"`, []any{"address"}}, {`,"address":"[::1]:443"`, []any{"address"}}, {`,"consumptionMultiplier":1.25`, []any{"consumptionMultiplier"}}, {`,"maxUsers":0`, []any{"maxUsers"}}, {`,"countryCode":"ru"`, []any{"countryCode"}}, {`,"regionId":"a"`, []any{"regionId"}}, {`,"hardening":{"ufw":true}`, []any{"hardening"}}, {`,"hardening":{"sshAllowlist":["192.0.2.1/33"]}`, []any{"hardening", "sshAllowlist", 0}}, {`,"dns":{"servers":[]}`, []any{"dns", "servers"}}, {`,"dns":{"servers":[{"address":"x","domains":[null]}]}`, []any{"dns", "servers", 0, "domains", 0}}, {`,"coreRecipes":null`, []any{"coreRecipes"}}, {`,"coreRecipes":{"naive":null}`, []any{"coreRecipes", "naive"}}, {`,"coreVersions":{"xray":null}`, []any{"coreVersions", "xray"}}, {`,"coreVersions":{"unknown":"1"}`, []any{"coreVersions"}}, {`,"intendedEngines":[{}]`, []any{"intendedEngines", 0}},
	} {
		_, err := Parse(body(tc.extra))
		var ve *ValidationError
		if !errors.As(err, &ve) || !reflect.DeepEqual(ve.Issues[0].Path, tc.path) {
			t.Errorf("%s: %#v", tc.extra, ve)
		}
	}
}
func TestRecipes(t *testing.T) {
	for _, tc := range []struct {
		module, mt, tools, tt string
		good                  bool
	}{
		{legacyModuleTag, legacyModuleCommit, legacyToolsTag, legacyToolsCommit, true}, {legacyModuleTag, legacyToolsCommit, legacyToolsTag, legacyToolsCommit, false}, {"v3.1.7", legacyToolsCommit, "v3.1.1-3", legacyModuleCommit, true}, {"v3.1.7", legacyToolsCommit, legacyToolsTag, legacyToolsCommit, false},
	} {
		a, _ := json.Marshal(map[string]string{"engine": "amneziawg", "moduleTag": tc.module, "moduleCommit": tc.mt, "toolsTag": tc.tools, "toolsCommit": tc.tt})
		_, err := Parse(body(`,"coreRecipes":{"amneziawg":` + string(a) + "}"))
		if (err == nil) != tc.good {
			t.Error(tc, err)
		}
	}
	for _, tc := range []struct {
		s    string
		good bool
	}{
		{`{"naive":{"engine":"naive","caddy":"v1.2.3","xcaddy":"v0.1.2","forwardproxy":"v0.0.0-20261124123456-abcdef012345"}}`, true},
		{`{"tproxy-server":{"engine":"tproxy-server","commit":"` + strings.Repeat("a", 40) + `"}}`, true},
		{`{"tproxy-server":{"engine":"naive","commit":"` + strings.Repeat("a", 40) + `"}}`, false}, {`{"xray":{}}`, false},
	} {
		_, err := Parse(body(`,"coreRecipes":` + tc.s))
		if (err == nil) != tc.good {
			t.Error(tc, err)
		}
	}
}
func TestCoreVersionOrder(t *testing.T) {
	for _, tc := range []struct {
		extra string
		want  []string
	}{
		{"", nil}, {`,"coreVersions":{}`, nil},
		{`,"coreVersions":{"singbox":"unknown-b","xray":"unknown-a","mtg":"unknown-c","singbox":"latest"}`, []string{"singbox", "xray", "mtg"}},
		{`,"coreVersions":{"xray":"unknown-a","singbox":"unknown-b"}`, []string{"xray", "singbox"}},
	} {
		got, err := Parse(body(tc.extra))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got.CoreVersionOrder, tc.want) {
			t.Fatalf("order %v, want %v", got.CoreVersionOrder, tc.want)
		}
		if len(tc.want) == 3 && got.CoreVersions["singbox"] != "latest" {
			t.Fatal("duplicate key did not keep its last value")
		}
		encoded, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		var wire map[string]any
		if err = json.Unmarshal(encoded, &wire); err != nil {
			t.Fatal(err)
		}
		for k := range wire {
			if strings.EqualFold(k, "coreVersionOrder") {
				t.Fatalf("metadata leaked under %q", k)
			}
		}
	}
}
