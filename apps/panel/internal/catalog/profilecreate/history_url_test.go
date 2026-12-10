package profilecreate

import "testing"

func TestOperatorRevisionURL(t *testing.T) {
	for _, key := range []string{"masqueradeUrl", "realityFallbackUpstream"} {
		for _, tc := range []struct {
			raw  string
			want bool
		}{
			{"https://example.invalid/@team/100%", true}, {"host.invalid:443", true}, {"https://example.invalid/foo?version=1", false},
			{"https://example.invalid/file#anchor", false}, {"https://user:pass@example.invalid/@team", false}, {"name@example.invalid", false},
		} {
			if visible(key, tc.raw) != tc.want {
				t.Errorf("wrong visibility for %s, case %q", key, tc.raw)
			}
		}
	}
}
