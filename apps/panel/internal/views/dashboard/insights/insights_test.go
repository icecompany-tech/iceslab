package insights

import "testing"

func TestCanonicalClientClassification(t *testing.T) {
	rules := familyRules()
	for raw, want := range map[string]string{"V2rayNG V2rayN": "v2rayNG", "Clash.Meta": "Clash.Meta", "curl/8 SFI/1": "sing-box", "Go-Http-Client": "Browser/Script", "\u212Aaring": "Other", "\u017Ftash": "Other", "\uFEFF": "Unknown", "\u0085": "Other"} {
		if got := family(&raw, rules); got != want {
			t.Errorf("%q: got %q, want %q", raw, got, want)
		}
	}
}
