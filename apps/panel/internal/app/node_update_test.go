package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodeinput"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func TestParseNodeUpdateValidationAndPresence(t *testing.T) {
	p, err := parseNodeUpdate([]byte(`{"name":"new","consumptionMultiplier":1.2,"regionId":null,"maxUsers":1,"dns":null}`))
	if err != nil {
		t.Fatal(err)
	}
	if p.Name == nil || *p.Name != "new" || p.ConsumptionMultiplier == nil || *p.ConsumptionMultiplier != 1.2 || !p.HasRegion || !p.HasMax || !p.HasDNS {
		t.Fatalf("unexpected parsed patch: %+v", p)
	}
	cleared, err := parseNodeUpdate([]byte(`{"countryCode":null,"domain":null}`))
	if err != nil || !cleared.HasCountry || !cleared.HasDomain || cleared.CountryCode != nil || cleared.Domain != nil {
		t.Fatalf("nullable fields were not preserved as clears: %+v, err=%v", cleared, err)
	}
	if _, err := parseNodeUpdate([]byte(`{"address":"a:1"}`)); err != nil {
		t.Fatalf("accepted Fastify-valid short host with port: %v", err)
	}
	for _, body := range []string{`{"consumptionMultiplier":null}`, `{"consumptionMultiplier":1.25}`, `{"consumptionMultiplier":101}`, `{"maxUsers":0}`, `{"regionId":"bad"}`, `{"name":null}`, `{"address":null}`, `{"name":"bad name"}`, `{"address":"host:65536"}`, `{"countryCode":"us"}`} {
		if _, err := parseNodeUpdate([]byte(body)); err == nil {
			t.Errorf("accepted invalid node patch %s", body)
		}
	}
}

func TestNodeWeightParity(t *testing.T) {
	omitted, err := parseNodeUpdate([]byte(`{}`))
	if err != nil || omitted.HasMax {
		t.Fatal("omitted weight should preserve previous value")
	}
	for _, tc := range []struct {
		raw   string
		valid bool
		want  int
	}{
		{"null", true, 0}, {"1", true, 1}, {"100000", true, 100000}, {"1e3", true, 1000},
		{"0", false, 0}, {"100001", false, 0}, {"1.5", false, 0}, {`"5"`, false, 0},
	} {
		create, createErr := nodeinput.Parse([]byte(`{"name":"n","address":"node.example","maxUsers":` + tc.raw + "}"))
		update, updateErr := parseNodeUpdate([]byte(`{"maxUsers":` + tc.raw + "}"))
		if (createErr == nil) != tc.valid || (updateErr == nil) != tc.valid {
			t.Fatalf("weight %s: create %v, update %v", tc.raw, createErr, updateErr)
		}
		if !tc.valid {
			continue
		}
		if !update.HasMax {
			t.Fatal("missing weight patch")
		}
		if tc.want == 0 {
			if create.MaxUsers != nil || update.MaxUsers != nil {
				t.Fatal("null must clear weight")
			}
		} else if create.MaxUsers == nil || *create.MaxUsers != tc.want || update.MaxUsers == nil || int(*update.MaxUsers) != tc.want {
			t.Fatalf("incorrect weight for %s", tc.raw)
		}
	}
}

func TestNodeSecretPatchRequiresAdminSession(t *testing.T) {
	ctx := context.Background()
	if nodeSecretPatchAllowed(ctx) {
		t.Fatal("anonymous request accepted")
	}
	if nodeSecretPatchAllowed(kernel.WithPrincipal(ctx, kernel.Principal{Role: "admin", Token: &kernel.TokenGrant{ID: uuid.NewString()}})) {
		t.Fatal("API token accepted for coreRecipes/hardening")
	}
	if !nodeSecretPatchAllowed(kernel.WithPrincipal(ctx, kernel.Principal{Role: "admin", AdminID: "admin-1"})) {
		t.Fatal("admin session rejected")
	}
}

func TestNodeHardeningValidation(t *testing.T) {
	for _, raw := range []string{
		`{"ufwLockdown":null}`,
		`{"sshAllowlist":null}`,
		`{"sshAllowlist":[null]}`,
		`{"ufwLockdown":"yes"}`,
		`{"unknown":true}`,
		`{"sshAllowlist":["192.0.2.1/33"]}`,
		`{"sshAllowlist":["192.0.2.1","192.0.2.2","192.0.2.3","192.0.2.4","192.0.2.5","192.0.2.6","192.0.2.7","192.0.2.8","192.0.2.9","192.0.2.10","192.0.2.11","192.0.2.12","192.0.2.13","192.0.2.14","192.0.2.15","192.0.2.16","192.0.2.17"]}`,
	} {
		if err := validateNodeHardening([]byte(raw)); err == nil {
			t.Errorf("accepted invalid hardening %s", raw)
		}
	}
	if err := validateNodeHardening([]byte(`{"ufwLockdown":true,"sshAllowlist":["2001:db8::1/64"]}`)); err != nil {
		t.Fatal(err)
	}
	if err := validateNodeHardening([]byte(`null`)); err != nil {
		t.Fatal(err)
	}
}

func TestValidateNodeDNSEditor(t *testing.T) {
	good := []byte(`{"dns":{"servers":[{"address":"1.1.1.1","domains":["example.com"],"expectIps":["192.0.2.0/24"]}],"queryStrategy":"UseIP"}}`)
	if err := validateNodeDNS(good); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`{"dns":{"servers":[]}}`,
		`{"dns":{"servers":[{"address":"1.1.1.1"},{"address":"1.1.1.1"}]}}`,
		`{"dns":{"servers":[{"address":"http://resolver.example"}]}}`,
		`{"dns":{"servers":[{"address":"1.1.1.1","expectIps":["not-an-ip"]}]}}`,
		`{"dns":{"servers":[{"address":"1.1.1.1","extra":true}]}}`,
		`{"dns":null,"extra":true}`,
	} {
		if err := validateNodeDNS([]byte(raw)); err == nil {
			t.Errorf("accepted invalid DNS %s", raw)
		}
	}
}

func TestParseNodeUpdatePolicyPresence(t *testing.T) {
	id := "00000000-0000-4000-8000-000000000001"
	p, err := parseNodeUpdate([]byte(`{"policyId":"` + id + `"}`))
	if err != nil || !p.HasPolicy || p.PolicyID == nil || p.PolicyID.String() != id {
		t.Fatalf("policy patch = %+v, err=%v", p, err)
	}
	p, err = parseNodeUpdate([]byte(`{"policyId":null}`))
	if err != nil || !p.HasPolicy || p.PolicyID != nil {
		t.Fatalf("policy clear = %+v, err=%v", p, err)
	}
}

func TestParseNodeUpdateRecipes(t *testing.T) {
	body := []byte(`{"coreRecipes":{"tproxy-server":{"engine":"tproxy-server","commit":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}}`)
	p, err := parseNodeUpdate(body)
	if err != nil || !p.HasCoreRecipes {
		t.Fatalf("recipe patch = %+v, err=%v", p, err)
	}
	if _, err := parseNodeUpdate([]byte(`{"coreRecipes":{"unknown":{"engine":"unknown"}}}`)); err == nil {
		t.Fatal("accepted unknown core recipe")
	}
	if _, err := parseNodeUpdate([]byte(`{"coreRecipes":null}`)); err == nil {
		t.Fatal("accepted null core recipes")
	}
}

func TestParseNodeUpdateCoreVersions(t *testing.T) {
	p, err := parseNodeUpdate([]byte(`{"coreVersions":{"xray":"v26.3.27","singbox":null}}`))
	if err != nil || !p.HasCoreVersions || p.CoreVersions["xray"] == nil || *p.CoreVersions["xray"] != "v26.3.27" || p.CoreVersions["singbox"] != nil {
		t.Fatalf("version patch = %+v, err=%v", p, err)
	}
	if _, err := parseNodeUpdate([]byte(`{"coreVersions":[]}`)); err == nil {
		t.Fatal("accepted array core versions")
	}
	p, err = parseNodeUpdate([]byte(`{"coreVersions":null}`))
	if err != nil || !p.CoreVersionsReset {
		t.Fatalf("version reset = %+v, err=%v", p, err)
	}
}

func TestRecipeOnlyUpdateDoesNotSetHardening(t *testing.T) {
	p, err := parseNodeUpdate([]byte(`{"coreRecipes":{"tproxy-server":{"engine":"tproxy-server","commit":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}}`))
	if err != nil || !p.HasCoreRecipes || p.HasHardening {
		t.Fatalf("recipe-only patch presence = %+v, err=%v", p, err)
	}
}

func TestPatchNodeRecipesKeepsRevisions(t *testing.T) {
	current := []byte(`{"tproxy-server":{"revision":2,"recipe":{"engine":"tproxy-server","commit":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}}`)
	patch := []byte(`{"tproxy-server":null}`)
	next, err := patchNodeRecipes(current, patch)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]struct {
		Revision int             `json:"revision"`
		Recipe   json.RawMessage `json:"recipe"`
	}
	if err := json.Unmarshal(next, &got); err != nil {
		t.Fatal(err)
	}
	if got["tproxy-server"].Revision != 3 || len(got["tproxy-server"].Recipe) > 0 && string(got["tproxy-server"].Recipe) != "null" {
		t.Fatalf("patched recipe = %+v", got["tproxy-server"])
	}
}

func TestNodeWriteFieldParity(t *testing.T) {
	for _, tc := range []struct {
		key, raw string
		valid    bool
	}{
		{"domain", `""`, false}, {"domain", `null`, true}, {"address", `"abc:+44"`, false},
		{"address", `"abc:000080"`, false}, {"address", `"abc:65535"`, true},
		{"address", `"` + strings.Repeat("x", 254) + `:1"`, false},
		{"dns", `null`, true}, {"dns", `{}`, false}, {"dns", `{"servers":[]}`, false},
		{"dns", `{"servers":[{"address":"192.0.2.1","domains":[null]}]}`, false},
		{"dns", `{"servers":[{"address":"192.0.2.1"}],"queryStrategy":"bad"}`, false},
		{"dns", `{"servers":[{"address":"192.0.2.1","extra":true}],"disableCache":false}`, true},
		{"coreVersions", `{"unknown":"v1"}`, false},
		{"coreVersions", `{"xray":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa@` + strings.Repeat("a", 64) + `"}`, true},
		{"coreVersions", `{"xray":"` + strings.Repeat("a", 65) + `"}`, false},
	} {
		body := map[string]json.RawMessage{"name": json.RawMessage(`"n"`), "address": json.RawMessage(`"node.test"`)}
		body[tc.key] = json.RawMessage(tc.raw)
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		create, cErr := nodeinput.Parse(raw)
		patch, pErr := parseNodeUpdate(raw)
		if (cErr == nil) != tc.valid || (pErr == nil) != tc.valid {
			t.Errorf("%s: create %v, update %v", raw, cErr, pErr)
			continue
		}
		if tc.valid && tc.key == "dns" {
			expected, err := json.Marshal(create.DNS)
			if err != nil || !patch.HasDNS || string(expected) != string(patch.DNS) {
				t.Fatalf("DNS normalization mismatch: %s vs %s", expected, patch.DNS)
			}
		}
	}
}
