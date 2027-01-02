package grewire

import (
	"reflect"
	"testing"
	"time"
)

// TestGREWireParity is the standalone NODE oracle for the shared GRE wire
// contract. Keep the values and JSON tags identical to packages/contract.
func TestGREWireParity(t *testing.T) {
	if GREControlPath != "/gre/control" || GREGenerationPath != "/gre/generation" ||
		GREIntentPath != "/gre/intent" || GREProofPath != "/gre/proof" ||
		GREProofLifetime != 30*time.Second {
		t.Fatal("GRE path or lease constants drifted")
	}
	phases := map[GREPhase]string{
		GREPrepare: "prepare", GREProbe: "probe", GREActivate: "activate", GRERemove: "remove",
		GREPrepared: "prepared", GREProbed: "probed", GREActivated: "activated", GRERemoved: "removed",
	}
	for got, want := range phases {
		if string(got) != want {
			t.Fatalf("phase=%q want %q", got, want)
		}
	}

	assertJSONFields(t, reflect.TypeOf(ChainGRETunnel{}), map[string]string{
		"LinkID": "linkId", "Revision": "revision", "Iface": "iface", "LocalOuter": "localOuter",
		"RemoteOuter": "remoteOuter", "LocalInnerCIDR": "localInnerCidr", "RemoteInner": "remoteInner", "MTU": "mtu",
	})
	assertJSONFields(t, reflect.TypeOf(GREGeneration{}), map[string]string{"NodeID": "nodeId", "Generation": "generation"})
	assertJSONFields(t, reflect.TypeOf(GREIdentity{}), map[string]string{
		"LinkID": "linkId", "Revision": "revision", "AttemptID": "attemptId", "NodeID": "nodeId",
		"PeerNodeID": "peerNodeId", "Generation": "generation", "PeerGeneration": "peerGeneration",
	})
	assertJSONFields(t, reflect.TypeOf(GRECommand{}), map[string]string{"Command": "command"})
	assertJSONFields(t, reflect.TypeOf(GREAdmittedIntent{}), map[string]string{
		"Material": "material", "ValidUntil": "validUntil", "RemoveOnly": "removeOnly,omitempty",
	})
	assertJSONFields(t, reflect.TypeOf(GREACK{}), map[string]string{"Phase": "phase", "ExpiresAt": "expiresAt,omitempty"})
	assertJSONFields(t, reflect.TypeOf(GREProofBundle{}), map[string]string{
		"NodeID": "nodeId", "Generation": "generation", "Intents": "intents,omitempty",
		"Peers": "peers,omitempty", "Drawing": "drawing,omitempty",
	})
	assertJSONFields(t, reflect.TypeOf(GREIntentProof{}), map[string]string{"Intent": "intent", "Withdraws": "withdraws,omitempty"})
	assertJSONFields(t, reflect.TypeOf(GREPeerProof{}), map[string]string{"Target": "target", "ACK": "ack", "Material": "material"})
	assertJSONFields(t, reflect.TypeOf(GREDrawingProof{}), map[string]string{"SHA256": "sha256", "ValidUntil": "validUntil", "Links": "links"})
	assertJSONFields(t, reflect.TypeOf(GREDrawingLinkProof{}), map[string]string{"Target": "target", "Peer": "peer", "Terminal": "terminal,omitempty"})
}

func assertJSONFields(t *testing.T, typ reflect.Type, want map[string]string) {
	t.Helper()
	for field, tag := range want {
		got, ok := typ.FieldByName(field)
		if !ok || got.Tag.Get("json") != tag {
			t.Fatalf("%s.%s json tag=%q want %q", typ.Name(), field, got.Tag.Get("json"), tag)
		}
	}
}
