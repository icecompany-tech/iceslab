package app

import "testing"

func TestDeviceFamilyPrecedence(t *testing.T) {
	patterns := newDevicePatterns()
	for agent, want := range map[string]string{
		"":                    "",
		"  ":                  "Unknown",
		"Mozilla/5.0 Hiddify": "Hiddify",
		"v2rayNG":             "v2rayNG",
		"v2rayN":              "v2rayN",
		"Clash.Meta":          "Clash.Meta",
		"Clash":               "Clash",
		"client SFI/1":        "sing-box",
		"xsfi/1":              "Other",
		"curl/8":              "Browser/Script",
	} {
		if got := patterns.family(agent); got != want {
			t.Errorf("%q: got %q, want %q", agent, got, want)
		}
	}
}
