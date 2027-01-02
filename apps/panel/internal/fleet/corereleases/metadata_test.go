package corereleases

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

// Keep the operator response aligned with runSchema: unknown publisher fields
// and even an old sha256 field must never escape through lastRun.
func TestProjectCoreRun(t *testing.T) {
	b := []byte(`{"at":"now","unknown":"fixture-marker","releases":[{"version":"26.1.1","unknown":"fixture-marker","assets":[{"arch":"amd64","file":"x.zip","verified":true,"issue":null,"sha256":"fixture-marker","extra":"fixture-marker"}]}]}`)
	r, e := projectRun(b)
	if e != nil {
		t.Fatal(e)
	}
	raw, e := json.Marshal(r)
	if e != nil || strings.Contains(string(raw), "fixture-marker") {
		t.Fatal("unprojected scan data")
	}
	if _, e := projectRun([]byte(`{"at":"now","releases":[{"version":"26.1.1","assets":[{}]}]}`)); e == nil {
		t.Error("invalid metadata accepted")
	}
	for _, tc := range []struct {
		u  string
		ok bool
	}{{"https://api.github.com/repos/a/b/releases?per_page=30", true}, {"https://api.github.com/repositories/17/releases/latest", true}, {"https://api.github.com/repos/a/b/releases/tags/v1", true}, {"https://example.test/repos/a/b/releases", false}, {"http://api.github.com/repos/a/b/releases", false}, {"https://api.github.com:9090/repos/a/b/releases", false}, {"https://api.github.com/other", false}} {
		u, e := url.Parse(tc.u)
		if e != nil || metadataURL(u) != tc.ok {
			t.Error("unexpected metadata path rule", tc.u)
		}
	}
}
