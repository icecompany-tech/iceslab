package appsettings_test

import (
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/appsettings"
)

func TestSubscriptionHostsMatchBrowserAuthority(t *testing.T) {
	for input, want := range map[string]string{
		"HTTPS://sub.example.test:65535": "sub.example.test:65535",
		"http://localhost:8040":          "localhost:8040",
		"127.0.0.1":                      "127.0.0.1",
		"my-sub.example":                 "my-sub.example",
		"256.256.256.256":                "", "127.1": "", "0x7f000001": "", "0177.0.0.1": "",
		"sub.123": "", "a.0xabcdef": "", "sub..test": "", "sub.test.": "",
		"-sub.test": "", "sub-.test": "", "sub.test:0": "", "sub.test:65536": "",
		strings.Repeat("a", 64) + ".test": "", strings.Repeat("abc.", 63) + "abc": "",
	} {
		if got := appsettings.NormalizeSubscriptionHost(input); got != want {
			t.Errorf("host %q yielded %q, want %q", input, got, want)
		}
	}
}
