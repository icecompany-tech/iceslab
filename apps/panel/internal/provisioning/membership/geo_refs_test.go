package membership

import (
	"reflect"
	"testing"
)

func TestRenderedGeoRefs(t *testing.T) {
	got, err := renderedGeoRefs([]byte(`{"policy":{"rules":[{"match":{"domain":["geosite:ads","domain:fixture.test","iceslab-example.test.json"]}}]},"dns":{"servers":[{"expectIps":["geoip:private"]}]},"chain":{"userCore":{"fragments":{"routingRules":[{"domain":["ext-domain:iceslab-mine.dat:ads"],"ip":["ext-ip:net:local"]}]}},"config":{"route":{"rule_set":[{"path":"iceslab-mine.ads.json"},{"path":"/etc/iceslab-node/geo/iceslab-mine.ads.json"}]}}}}`))
	want := map[string][]string{"geosite": nil, "geoip": nil, "mine": {"ads"}, "net": nil}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatal("wrong Geo dependencies")
	}
	for _, raw := range []string{`"ext:../bad:ads"`, `"geoip:"`, `"ext:foo.dat:ads"`, `{`} {
		if _, err := renderedGeoRefs([]byte("{\"policy\":{\"rules\":[{\"match\":{\"domain\":[" + raw + "]}}]}}")); err == nil {
			t.Fatal("accepted invalid reference")
		}
	}
}

func TestRenderedGeoRefsRejectsInvalidRuleSetPath(t *testing.T) {
	if _, err := renderedGeoRefs([]byte(`{"chain":{"config":{"route":{"rule_set":[{"path":"/etc/iceslab-node/geo/iceslab-x.bad/tag.json"}]}}}}`)); err == nil {
		t.Fatal("accepted malformed rule set path")
	}
}
