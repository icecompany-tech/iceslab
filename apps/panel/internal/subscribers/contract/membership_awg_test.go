package contract

import (
	"slices"
	"testing"

	"github.com/google/uuid"
	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestAmbiguousAWGBindingsCannotDisplaceIndependentReadyGrants(t *testing.T) {
	node, direct := uuid.New(), uuid.New()
	three := int16(3)
	first := catalog.ServedBinding{ID: uuid.New(), ProfileID: uuid.New(), NodeID: node, Protocol: "amneziawg", Port: 5001, AWGProfileSubnet: "10.0.1.0/24", AWGEffectiveSubnet: "10.0.1.0/24"}
	second := first
	second.ID, second.ProfileID = uuid.New(), uuid.New()
	v3 := catalog.ServedBinding{ID: uuid.New(), ProfileID: uuid.New(), NodeID: node, Protocol: "amneziawg", Port: 5002, AwgProtocol: &three, AWGProfileSubnet: "10.0.3.0/24", AWGEffectiveSubnet: "10.0.3.0/24"}
	interfaces := servedAWG([]catalog.ServedBinding{first, second, v3})[node]
	// There are no stored rows for either tied binding. Neither is a safe
	// candidate even with a valid key and an independently ready generation.
	ips := map[uuid.UUID]string{v3.ProfileID: "10.0.3.2"}
	for _, binding := range []uuid.UUID{first.ID, second.ID} {
		scope := map[uuid.UUID]bool{direct: true, binding: true, v3.ID: true}
		creds := wire.ProtocolCredentials{AmneziaWGPublicKey: "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE="}
		if peers := interfaces.retainPrepared(&creds, scope, ips); peers.complete || len(peers.missing) > 0 {
			t.Fatal("ambiguous 1.x port counted as complete")
		}
		if len(scope) != 2 || !scope[direct] || !scope[v3.ID] || creds.AmneziaWGAllowedIP != "" || creds.AmneziaWGAllowedIP3 != ips[v3.ProfileID] {
			t.Fatal("an ambiguous port affected an independent ready grant")
		}
	}
}

func TestAWGAllocationCandidates(t *testing.T) {
	const key = "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE="
	const subnet = "10.0.0.0/29"
	for _, tc := range []struct {
		name, profile, effective, key, ip string
		allocated, ready                  bool
		requestSubnet                     string
	}{
		{"fresh", subnet, subnet, key, "", false, false, subnet},
		{"wrong key format", subnet, subnet, "fixture", "", false, false, ""},
		{"nonzero Base64 padding bits", subnet, subnet, key[:42] + "F=", "", false, false, ""},
		{"no key", subnet, subnet, "", "", false, false, ""},
		{"reserved network", subnet, subnet, key, "10.0.0.0", true, false, ""},
		{"reserved gateway", subnet, subnet, key, "10.0.0.1", true, false, ""},
		{"reserved broadcast", subnet, subnet, key, "10.0.0.7", true, false, ""},
		{"outside range", subnet, subnet, key, "10.0.0.8", true, false, ""},
		{"invalid existing address", subnet, subnet, key, "", true, false, ""},
		{"existing first", subnet, subnet, key, "10.0.0.2", true, true, ""},
		{"existing last", subnet, subnet, key, "10.0.0.6", true, true, ""},
		{"absent effective", subnet, "", key, "", false, false, ""},
		{"outdated existing subnet", subnet, "10.0.0.0/30", key, "10.0.0.2", true, false, ""},
		{"different effective", subnet, "10.0.9.0/29", key, "", false, false, ""},
		{"effective non-network IP", subnet, "10.0.0.1/29", key, "", false, false, ""},
		{"existing peer on nonstandard gateway", subnet, "10.0.0.1/29", key, "10.0.0.3", true, true, ""},
		{"existing peer collides with actual gateway", subnet, "10.0.0.1/29", key, "10.0.0.2", true, false, ""},
		{"gateway in another subnet", subnet, "10.0.0.7/29", key, "10.0.0.3", true, false, ""},
		{"effective network unparseable by agent", subnet, "010.0.0.0/29", key, "", false, false, ""},
		{"canonical override of legacy profile", "010.0.0.1/29", subnet, key, "", false, false, subnet},
		{"leading zero prefix accepted by node", "10.0.0.0/8", "10.0.0.0/08", key, "", false, false, "10.0.0.0/8"},
		{"unsupported prefix", "10.0.0.0/31", "10.0.0.0/31", key, "", false, false, ""},
		{"IPv6", "fd00::/64", "fd00::/64", key, "", false, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := catalog.ServedBinding{ID: uuid.New(), ProfileID: uuid.New(), Protocol: "amneziawg",
				AWGProfileSubnet: tc.profile, AWGEffectiveSubnet: tc.effective}
			pair := membershipAWG{{b}}
			ips := map[uuid.UUID]string{}
			if tc.allocated {
				ips[b.ProfileID] = tc.ip
			}
			scope := map[uuid.UUID]bool{b.ID: true}
			c := wire.ProtocolCredentials{AmneziaWGPublicKey: tc.key}
			peers := pair.retainPrepared(&c, scope, ips)
			var want []AWGPeerRequest
			if tc.requestSubnet != "" {
				want = []AWGPeerRequest{{ProfileID: b.ProfileID, Subnet: tc.requestSubnet}}
			}
			if peers.complete != tc.ready || scope[b.ID] != tc.ready || !slices.Equal(peers.missing, want) {
				t.Fatal("incorrect ready scope or allocation request")
			}
			target := &MembershipTarget{Add: &wire.AddUserRequest{}, preparedAWG: peers.ready}
			req := AWGPeerRequest{ProfileID: b.ProfileID, Subnet: subnet}
			if target.HasAWGPeer(req) != tc.ready || target.HasAWGPeer(AWGPeerRequest{ProfileID: b.ProfileID, Subnet: "10.0.0.0/28"}) {
				t.Fatal("post-allocation check did not match the served profile and pool")
			}
			target.Add = nil
			if target.HasAWGPeer(req) {
				t.Fatal("removed scope confirmed an allocated peer")
			}
			if tc.ready && c.AmneziaWGAllowedIP != tc.ip || !tc.ready && c.AmneziaWGAllowedIP != "" {
				t.Fatal("incorrect address in agent credentials")
			}
		})
	}
}
