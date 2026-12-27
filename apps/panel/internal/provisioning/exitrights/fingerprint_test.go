package exitrights

import (
	"testing"
)

func TestRequestFingerprintIsDeterministicAndLengthDelimited(t *testing.T) {
	first := Request{UserID: "a", SquadID: "bc", PoolID: "pool", Product: "p", Protocol: "vless", ACL: ACL{
		BaseProducts: map[string]bool{"z": true, "a": true}, PersonalIDs: map[string]bool{"two": true, "one": true},
	}}
	second := Request{UserID: "a", SquadID: "bc", PoolID: "pool", Product: "p", Protocol: "vless", ACL: ACL{
		BaseProducts: map[string]bool{"a": true, "z": true}, PersonalIDs: map[string]bool{"one": true, "two": true},
	}}
	want := requestFingerprint(first)
	for i := 0; i < 100; i++ {
		if got := requestFingerprint(second); got != want {
			t.Fatalf("iteration %d got %s want %s", i, got, want)
		}
	}
	boundaryA := requestFingerprint(Request{UserID: "a", SquadID: "bc", PoolID: "pool", Product: "p"})
	boundaryB := requestFingerprint(Request{UserID: "ab", SquadID: "c", PoolID: "pool", Product: "p"})
	if boundaryA == boundaryB {
		t.Fatal("fingerprint boundary collision")
	}
}

func TestRequestFingerprintSeparatesACLSections(t *testing.T) {
	for _, tc := range []struct {
		name        string
		left, right ACL
	}{
		{"group", ACL{BaseProducts: boolSet("group")}, ACL{GroupProducts: boolSet("group")}},
		{"denied", ACL{PersonalProducts: boolSet("denied")}, ACL{DeniedProducts: boolSet("denied")}},
		{"dedicated-node", ACL{PersonalIDs: boolSet("dedicated-node")}, ACL{DedicatedNodeIDs: boolSet("dedicated-node")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if requestFingerprint(Request{ACL: tc.left}) == requestFingerprint(Request{ACL: tc.right}) {
				t.Fatal("an ACL key matching a section name must remain in its original section")
			}
		})
	}
	disabled := Request{ACL: ACL{BaseProducts: map[string]bool{"group": false}}}
	if requestFingerprint(disabled) != requestFingerprint(Request{}) {
		t.Fatal("disabled keys must not affect the section count")
	}
}
