package awgports

import (
	"github.com/google/uuid"
	"strings"
	"testing"
	"time"
)

func TestPortBoundsAndServiceConflicts(t *testing.T) {
	now := time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC)
	r := Request{ID: uuid.New(), DeviceID: uuid.New(), AttemptID: uuid.New(), GrantVersion: 1, DeviceRevision: 1, DeliveryRevision: 2, RouteRevision: 1, Transport: "tcp", First: 31000, Last: 31002, PeerFirst: 65533}
	if !r.Valid() {
		t.Fatal("valid port range refused")
	}
	overflow := r
	overflow.PeerFirst++
	if overflow.Valid() {
		t.Fatal("translated range overflow allowed")
	}
	const core = `{"observedAt":"2026-12-28T00:55:00Z","cores":[{"name":"xray","reservedPorts":[{"port":31001,"owner":"test","transport":"udp"}]}]}`
	const chain = `{"running":true,"reservedPorts":[{"owner":"link","port":31002,"transport":"tcp"}]}`
	for _, tc := range []struct {
		name, addr, cores, chain string
		expected, free           bool
	}{
		{"other transport", "example.test:3333", core, "", false, true},
		{"admin port", "example.test:31000", core, "", false, false},
		{"unresolved admin socket", "example.test", core, "", false, false},
		{"core service", "example.test:3333", strings.Replace(core, "udp", "tcp", 1), "", false, false},
		{"missing inventory", "example.test:3333", "{}", "", false, false},
		{"missing port list", "example.test:3333", `{"observedAt":"2026-12-28T00:55:00Z","cores":[{"name":"xray"}]}`, "", false, false},
		{"null port list", "example.test:3333", `{"observedAt":"2026-12-28T00:55:00Z","cores":[{"name":"xray","reservedPorts":null}]}`, "", false, false},
		{"empty port lists", "example.test:3333", `{"observedAt":"2026-12-28T00:55:00Z","cores":[{"name":"xray","reservedPorts":[]}]}`, `{"reservedPorts":[]}`, true, true},
		{"unknown core", "example.test:3333", strings.Replace(core, "xray", "", 1), "", false, false},
		{"expired", "example.test:3333", strings.Replace(core, "00:55", "00:40", 1), "", false, false},
		{"future", "example.test:3333", strings.Replace(core, "00:55", "01:01", 1), "", false, false},
		{"missing chain", "example.test:3333", core, "", true, false},
		{"unknown chain", "example.test:3333", core, "{}", true, false},
		{"chain service", "example.test:3333", core, chain, true, false},
		{"other port", "example.test:3333", core, strings.Replace(chain, "31002", "31003", 1), true, true},
	} {
		if got := r.servicesFree(tc.addr, []byte(tc.cores), []byte(tc.chain), tc.expected, now); got != tc.free {
			t.Errorf("%s: free=%v", tc.name, got)
		}
	}
}
