package profileinput

import (
	"strings"
	"testing"
)

func TestCreateJSONNumberAndURLBoundaries(t *testing.T) {
	const prefix = `{"name":"test","protocol":"hysteria","config":`
	for _, raw := range []string{prefix + `{},"extra":1e400}`, prefix + `{"extra":[-1e400]}}`} {
		if _, err := Parse([]byte(raw)); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		value string
		valid bool
	}{{"\ufeffhttps://example.invalid/\ufeff", true}, {"\u0085https://example.invalid/\u0085", false}} {
		x, err := Parse([]byte(prefix + `{"masqueradeUrl":"` + tc.value + `"}}`))
		if (err == nil) != tc.valid {
			t.Fatalf("url validity: %v", err)
		}
		if err == nil && x.Config["masqueradeUrl"] != "https://example.invalid/" {
			t.Fatal("URL did not normalize")
		}
	}
	for _, tc := range []struct{ raw, want string }{{"1e400", "Infinity"}, {"-1e400", "-Infinity"}} {
		_, err := Parse([]byte(prefix + `{"brutalUpMbps":` + tc.raw + `}}`))
		v, ok := err.(*ValidationError)
		if !ok || len(v.Issues) != 1 || v.Issues[0]["received"] != tc.want || !strings.Contains(v.Issues[0]["message"].(string), tc.want) {
			t.Fatalf("numeric issue = %#v", err)
		}
	}
}
