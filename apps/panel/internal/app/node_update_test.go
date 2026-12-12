package app

import "testing"

func TestParseNodeUpdateValidationAndPresence(t *testing.T) {
	p, err := parseNodeUpdate([]byte(`{"name":"new","consumptionMultiplier":1.2,"regionId":null,"maxUsers":0,"dns":null}`))
	if err != nil {
		t.Fatal(err)
	}
	if p.Name == nil || *p.Name != "new" || p.ConsumptionMultiplier == nil || *p.ConsumptionMultiplier != 1.2 || !p.HasRegion || !p.HasMax || !p.HasDNS {
		t.Fatalf("unexpected parsed patch: %+v", p)
	}
	for _, body := range []string{`{"consumptionMultiplier":1.25}`, `{"consumptionMultiplier":101}`, `{"maxUsers":-1}`, `{"regionId":"bad"}`} {
		if _, err := parseNodeUpdate([]byte(body)); err == nil {
			t.Errorf("accepted invalid node patch %s", body)
		}
	}
}
