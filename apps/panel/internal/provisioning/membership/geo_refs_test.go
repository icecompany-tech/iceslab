package membership

import (
	"reflect"
	"testing"
)

func TestRenderedGeoRefs(t *testing.T) {
	got, err := renderedGeoRefs([]byte(`{"rules":["geosite:ads","geoip:private","ext-domain:iceslab-mine.dat:ads","ext-ip:net:local","domain:fixture.test"],"chain":{"file":"iceslab-mine.ads.json","path":"/etc/iceslab-node/geo/iceslab-mine.ads.json"}}`))
	want := map[string][]string{"geosite": nil, "geoip": nil, "mine": {"ads"}, "net": nil}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatal("wrong Geo dependencies")
	}
	for _, raw := range []string{`"ext:../bad:ads"`, `"geoip:"`, `"iceslab-x.bad/tag.json"`, `"ext:foo.dat:ads"`, `{`} {
		if _, err := renderedGeoRefs([]byte(raw)); err == nil {
			t.Fatal("accepted invalid reference")
		}
	}
}
