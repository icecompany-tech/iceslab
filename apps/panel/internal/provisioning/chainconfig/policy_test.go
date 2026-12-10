package chainconfig

import (
	"slices"
	"testing"
)

// Бк-167, the JS and RE2 grammars part, for a `regexp:` entry of a route policy or
// a node policy rule. The judge is RE2 because the node is: xray matches `regexp:`
// and sing-box `domain_regex` with Go's regexp, so an entry RE2 refuses fails the
// whole config of the core it is drawn into. The old code asked JavaScript
// (policy-entries.ts, new RegExp) and drew such an entry; Go leaves it out, as both
// leave out an entry that does not read at all. Each pattern below was run on both
// engines (node 24, go1.27.3, 10.11). The copy holds no `regexp:` entry (10.11).
func TestARegexpEntryIsJudgedByRE2(t *testing.T) {
	for _, p := range []string{`[^]x`, "\\" + "u0041", `\cJ`, `(?<=a)b`, `(a)\1`} {
		if kind := classify("regexp:" + p); kind != "" {
			t.Errorf("%q: JavaScript only, drawn as %q", p, kind)
		}
	}
	// RE2 reads these, JavaScript refused them at the save, so none is stored yet.
	for _, p := range []string{`(?P<n>a)`, `(?U)a+`} {
		if kind := classify("regexp:" + p); kind != "domain" {
			t.Errorf("%q: RE2 reads it, got %q", p, kind)
		}
	}
	if kind := classify("regexp:"); kind != "" {
		t.Errorf("an empty regexp: entry read as %q", kind)
	}
	domain, ip := SplitPolicyEntries([]string{"regexp:[^]x", "regexp:^ads\\.", "geoip:ru"})
	if !slices.Equal(domain, []string{"regexp:^ads\\."}) || !slices.Equal(ip, []string{"geoip:ru"}) {
		t.Errorf("split: %v %v", domain, ip)
	}
}

func TestPolicyEntryWhitespaceMatchesFastify(t *testing.T) {
	domain, ips := SplitPolicyEntries([]string{
		"\uFEFFdomain:example.org\uFEFF", "keyword:a\u00a0b", "full:a\u0085b",
		"\uFEFF192.0.2.0/24", "192.0.2.1\u0085",
	})
	if !slices.Equal(domain, []string{"domain:example.org", "full:a\u0085b"}) ||
		!slices.Equal(ips, []string{"192.0.2.0/24"}) {
		t.Fatalf("domain %q, ip %q", domain, ips)
	}
	if !IsPortList("\uFEFF443\uFEFF,80") || IsPortList("443\u0085") {
		t.Fatal("port list used a different whitespace class")
	}
}
