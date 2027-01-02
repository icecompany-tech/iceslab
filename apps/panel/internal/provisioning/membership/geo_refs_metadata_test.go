package membership

import (
	"reflect"
	"testing"
)

// Geo-looking strings in credentials and metadata are opaque values.  Only
// routing rules and chain rule-set paths are dependencies that membership
// delivery must discover.
func TestRenderedGeoRefsIgnoresCredentialsAndMetadata(t *testing.T) {
	raw := []byte(`{
  "inbounds": [{
    "config": {"password": "geosite:secret"},
    "server": "ext:inbound-secret:tag",
    "metadata": "geoip:private"
  }],
  "outbounds": [{"settings": {"password": "geosite:outbound-secret"}}],
  "cascade": {"fragments": {"routingRules": [{
    "domain": ["geosite:ads", "ext:mine:ads"],
    "ip": ["geoip:private", "ext-ip:net:local"]
  }]}},
  "chain": {"config": {"route": {"rule_set": [
    {"path": "/etc/iceslab-node/geo/iceslab-mine.ads.json"}
  ]}}}
}`)

	got, err := renderedGeoRefs(raw)
	if err != nil {
		t.Fatalf("renderedGeoRefs: %v", err)
	}
	want := map[string][]string{
		"geosite": nil,
		"geoip":   nil,
		"mine":    {"ads"},
		"net":     nil,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("refs=%v, want %v (credentials/metadata must be ignored)", got, want)
	}
}
