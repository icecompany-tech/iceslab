package clientip_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/clientip"
)

// testdata/proxy-addr.json is what the old backend's own libraries answer
// (@fastify/proxy-addr with lib/util/ip.ts trustProxyHops), made once by
// testdata/proxy-addr.mjs. The address the limit and the journal key on has to be
// the same on both sides of the edge.
func TestTheSameClientAsTheOldBackend(t *testing.T) {
	raw, err := os.ReadFile("testdata/proxy-addr.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Socket string `json:"socket"`
		XFF    string `json:"xff"`
		Hops   int    `json:"hops"`
		Want   string `json:"want"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range cases {
		var xff []string
		if c.XFF != "" {
			xff = []string{c.XFF}
		}
		got := clientip.New(c.Hops).From(c.Socket+":12345", xff)
		if got != c.Want {
			t.Errorf("socket %s xff %q hops %d: got %q, the old backend reads %q", c.Socket, c.XFF, c.Hops, got, c.Want)
		}
	}
}

func TestAForgedHeaderDoesNotMoveTheClient(t *testing.T) {
	r := clientip.New(1)
	for _, forged := range []string{"8.8.8.8, 203.0.113.9", "1.1.1.1,2.2.2.2, 203.0.113.9"} {
		if got := r.From("10.0.0.2:1", []string{forged}); got != "203.0.113.9" {
			t.Errorf("%q moved the client to %q", forged, got)
		}
	}
}

func TestSeveralHeadersReadAsOne(t *testing.T) {
	got := clientip.New(2).From("10.0.0.2:1", []string{"8.8.8.8", "203.0.113.9, 10.0.0.3"})
	if got != "203.0.113.9" {
		t.Fatalf("got %q", got)
	}
}

// Where this side answers otherwise than the old backend's isPublicRoutableIp, on
// purpose (Bk-6, DECISIONS 07.11, listed in bets/c0-skeleton.md). testdata/routable.json
// is the old function's own answer, so a difference not named here goes red.
func namedDifferences() map[string]bool {
	return map[string]bool{
		// The old side matches strings: the long forms of loopback and of the
		// unspecified address read to it as public.
		"0:0:0:0:0:0:0:1": false,
		"0:0:0:0:0:0:0:0": false,
		"0::1":            false,
		// All of fe80::/10, not only what starts with "fe80:".
		"fe81::1": false,
		"fe90::1": false,
		"febf::1": false,
		// The documentation range with a leading zero.
		"2001:0db8::1": false,
		// IPv4 multicast, which the old side has no line for.
		"224.0.0.1":       false,
		"239.255.255.255": false,
		// An IPv4-mapped address in its other spellings.
		"0:0:0:0:0:ffff:10.0.0.1": false,
		"::ffff:0808:0808":        true,
		// Ordinary global addresses the old prefix match takes for fc00::/7 and ff00::/8.
		"fc::1": true,
		"fd::1": true,
		"ff::1": true,
	}
}

func TestEveryAnswerMatchesTheOldBackendButTheNamedOnes(t *testing.T) {
	raw, err := os.ReadFile("testdata/routable.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		IP string `json:"ip"`
		TS bool   `json:"ts"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("no cases")
	}
	named := namedDifferences()
	seen := 0
	for _, c := range cases {
		got := clientip.IsPublicRoutable(c.IP)
		want, isNamed := named[c.IP]
		switch {
		case isNamed:
			seen++
			if got != want || got == c.TS {
				t.Errorf("%q: named as a difference, here %v, the old backend %v", c.IP, got, c.TS)
			}
		case got != c.TS:
			t.Errorf("%q: here %v, the old backend %v, and the difference is not named", c.IP, got, c.TS)
		}
	}
	if seen != len(named) {
		t.Errorf("%d of %d named differences are in the data", seen, len(named))
	}
}

func TestIsPublicRoutable(t *testing.T) {
	for ip, want := range map[string]bool{
		"8.8.8.8":         true,
		"2606:4700::1111": true,
		"10.0.0.1":        false,
		"127.0.0.1":       false,
		"169.254.1.1":     false,
		"172.16.0.1":      false,
		"192.168.1.1":     false,
		"0.1.2.3":         false,
		"100.64.0.1":      false,
		"::1":             false,
		"::":              false,
		"fc00::1":         false,
		"fd00::1":         false,
		"fe80::1":         false,
		"ff02::1":         false,
		"2001:db8::1":     false,
		"::ffff:10.0.0.1": false,
		"::ffff:8.8.8.8":  true,
		"not an address":  false,
		"":                false,
		// Bk-6: what a string match on the old side lets through.
		"0:0:0:0:0:0:0:1": false,
		"febf::1":         false,
	} {
		if got := clientip.IsPublicRoutable(ip); got != want {
			t.Errorf("%q = %v, want %v", ip, got, want)
		}
	}
}
