package cascadeconfig

import (
	"reflect"
	"testing"
)

func TestHandoverProfileDenialBeforeNodeShortcut(t *testing.T) {
	secret := "synthetic"
	in := Topology{
		Positions:  []Position{{NodeIDs: []string{"entry"}}},
		Directions: []Direction{{Tag: 1, Outbound: true}, {Tag: 2, Outbound: true}},
		Policies:   []Policy{{Ordinal: 23, BlockDomains: []string{"domain:blocked.google.test", "192.0.2.0/24"}, DirectDomains: []string{"domain:google.test"}}},
		Auto:       true, ChainSocksPassword: &secret, ClosedEntryGate: true,
		EntryUserGate: map[string]map[int]bool{"a": {5889: true, 5890: true, 65512: true}, "b": {1: true}},
	}
	for _, bypass := range []bool{false, true} {
		in.HandoverBypass = bypass
		h, err := TopologyFragments("entry", in)
		if err != nil || h == nil {
			t.Fatal("missing handover")
		}
		var got []Obj
		for _, r := range h.RoutingRules {
			if r["outboundTag"] == "direct" {
				t.Fatal("entry granted a chain exception")
			}
			if r["domain"] != nil || r["ip"] != nil {
				got = append(got, r)
			}
		}
		if !bypass {
			if len(got) != 0 {
				t.Fatal("ordinary handover changed")
			}
			continue
		}
		expected := []Obj{
			{"type": "field", "vlessRoute": "5889,5890,65512", "user": []string{"a"}, "outboundTag": "blocked", "domain": []string{"domain:blocked.google.test"}},
			{"type": "field", "vlessRoute": "5889,5890,65512", "user": []string{"a"}, "outboundTag": "blocked", "ip": []string{"192.0.2.0/24"}},
		}
		if len(h.RoutingRules) < 4 || !reflect.DeepEqual(expected, got) || !reflect.DeepEqual(expected, h.RoutingRules[1:3]) {
			t.Fatalf("unexpected profile guards: %v", got)
		}
	}
}
