package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/chain"
	wire "github.com/icecompany-tech/iceslab/apps/node/internal/grewire"
)

func TestGRERenewalKeepsIncumbentProofUntilPromotion(t *testing.T) {
	a := NewGREProofAuthority().(*greProofAuthority)
	now := time.Now().UTC()
	a.clock = func() time.Time { return now }
	boot := wire.GREGeneration{NodeID: uuid.New(), Generation: uuid.New()}
	if err := a.attach(boot); err != nil {
		t.Fatal(err)
	}
	id := wire.GREIdentity{NodeID: boot.NodeID, Generation: boot.Generation, LinkID: uuid.New(), AttemptID: uuid.New(),
		PeerNodeID: uuid.New(), PeerGeneration: uuid.New(), Revision: "9"}
	old := wire.GREAdmittedIntent{GREIdentity: id, ValidUntil: now.Add(15 * time.Second), Material: wire.ChainGRETunnel{LinkID: id.LinkID.String(),
		Revision: id.Revision, Iface: "gre-l3", LocalInnerCIDR: "172.23.197.1/32", RemoteInner: "172.23.197.2", LocalOuter: "198.18.0.1", RemoteOuter: "198.18.0.2", MTU: 1400}}
	next := old
	next.Revision, next.AttemptID, next.Material.Revision, next.ValidUntil = "10", uuid.New(), "10", now.Add(25*time.Second)
	next.Predecessor = &wire.GREPredecessor{Revision: old.Revision, AttemptID: old.AttemptID}
	peer := func(i wire.GREAdmittedIntent, phase wire.GREPhase) wire.GREPeerProof {
		m := i.Material
		m.LocalOuter, m.RemoteOuter = m.RemoteOuter, m.LocalOuter
		m.LocalInnerCIDR, m.RemoteInner = "172.23.197.2/32", "172.23.197.1"
		return wire.GREPeerProof{Target: i.GREIdentity, Material: m, ACK: wire.GREACK{
			GREIdentity: greOtherEnd(i.GREIdentity), Phase: phase, ExpiresAt: &i.ValidUntil}}
	}
	bundle := func(i wire.GREAdmittedIntent) wire.GREProofBundle {
		return wire.GREProofBundle{NodeID: boot.NodeID, Generation: boot.Generation, Intents: []wire.GREIntentProof{{Intent: i}},
			Peers: []wire.GREPeerProof{peer(i, wire.GREPrepared)}}
	}
	digest := sha256.Sum256([]byte("synthetic incumbent"))
	first := bundle(old)
	first.Drawing = &wire.GREDrawingProof{SHA256: hex.EncodeToString(digest[:]), ValidUntil: old.ValidUntil,
		Links: []wire.GREDrawingLinkProof{{Target: old.GREIdentity, Peer: peer(old, wire.GREActivated).ACK}}}
	if err := a.receive(first); err != nil {
		t.Fatal(err)
	}
	for _, edit := range []func(*wire.GREAdmittedIntent){
		func(i *wire.GREAdmittedIntent) { i.PeerGeneration = uuid.New() },
		func(i *wire.GREAdmittedIntent) { i.Material.MTU-- },
		func(i *wire.GREAdmittedIntent) {
			i.Predecessor = &wire.GREPredecessor{Revision: "9", AttemptID: uuid.New()}
		},
	} {
		changed := next
		edit(&changed)
		if err := a.receive(bundle(changed)); err == nil {
			t.Fatal("a successor with different identity or material was admitted")
		}
	}
	if err := a.receive(bundle(next)); err != nil {
		t.Fatal(err)
	}
	// Exercise value equality after decoding the same JSON to separate pointers.
	var decoded wire.GREProofBundle
	if err := json.Unmarshal(greSmokeJSON(t, bundle(next)), &decoded); err != nil {
		t.Fatal(err)
	}
	if err := a.receive(decoded); err != nil {
		t.Fatalf("identical staged proof replay: %v", err)
	}
	for _, attempt := range []wire.GREAdmittedIntent{old, next} {
		if _, _, err := a.PeerProof(t.Context(), greOtherEnd(attempt.GREIdentity), wire.GREPrepared); err != nil {
			t.Fatalf("attempt scoped peer proof unavailable: %v", err)
		}
	}
	if _, err := a.AuthorizeDrawing(t.Context(), digest); err != nil {
		t.Fatal("staging revoked the incumbent drawing")
	}
	stagedDrawing := bundle(next)
	stagedDrawing.Drawing = &wire.GREDrawingProof{SHA256: hex.EncodeToString(digest[:]), ValidUntil: next.ValidUntil,
		Links: []wire.GREDrawingLinkProof{{Target: next.GREIdentity, Peer: peer(next, wire.GREActivated).ACK}}}
	if err := a.receive(stagedDrawing); !errors.Is(err, chain.ErrGREUnverified) {
		t.Fatalf("drawing advanced before local promotion: %v", err)
	}
	if err := a.promoteRenewal(next); err != nil {
		t.Fatal(err)
	}
	if _, err := a.AuthorizeDrawing(t.Context(), digest); !errors.Is(err, chain.ErrGREUnverified) {
		t.Fatalf("old drawing proof survived promotion: %v", err)
	}
	if err := a.receive(stagedDrawing); err != nil {
		t.Fatalf("paired successor drawing rejected: %v", err)
	}
	if _, err := a.AuthorizeDrawing(t.Context(), digest); err != nil {
		t.Fatal(err)
	}
	intentJSON := greSmokeJSON(t, next)
	for _, value := range [][]byte{
		intentJSON,
		bytes.Replace(intentJSON, []byte(`"predecessor":{"revision":"9","attemptId":"`+old.AttemptID.String()+`"}`), []byte(`"predecessor":null`), 1),
		bytes.Replace(intentJSON, []byte(`"revision":"9"`), []byte(`"revision":"9","revision":"9"`), 1),
	} {
		_, _, _, err := decodeGREIntent(bytes.NewReader(value))
		if (err == nil) != bytes.Equal(value, intentJSON) {
			t.Fatalf("predecessor strict decoding returned %v", err)
		}
	}
}
