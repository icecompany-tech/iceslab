package app

import (
	"encoding/json"
	"testing"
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
