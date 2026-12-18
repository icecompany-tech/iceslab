package cascades

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestGREPhaseCarriesAuthenticatedPeerReceipt(t *testing.T) {
	now := time.Date(2026, 12, 18, 2, 0, 0, 0, time.UTC)
	expires := now.Add(time.Second)
	a := GREAllocation{CascadeID: uuid.New(), LinkID: uuid.New(), From: uuid.New(), To: uuid.New(),
		FromOuter: "198.51.100.2", ToOuter: "198.51.100.3", Slot: 1, MTU: 1400, Revision: 5}
	s := greAttemptState{ID: uuid.New(), Allocation: a, Revision: a.Revision,
		Generations: GREGenerations{From: uuid.New(), To: uuid.New()}, Phase: wire.GREPrepare, Deadline: expires}
	for i := range s.Acks {
		ack := wire.GREACK{GREIdentity: s.identity(i), Phase: wire.GREPrepared, ExpiresAt: &expires}
		if err := s.accept(ack, now); err != nil {
			t.Fatal(err)
		}
	}
	probe, err := s.progress(now)
	if err != nil || len(probe.Commands) != 2 {
		t.Fatalf("probe commands: %v", err)
	}
	for i, c := range probe.Commands {
		other := probe.Commands[1-i]
		p := c.PeerProof
		if p == nil || p.Target != c.GREIdentity || p.ACK.GREIdentity != other.GREIdentity ||
			p.ACK.Phase != wire.GREPrepared || p.ACK.ExpiresAt == nil || !p.ACK.ExpiresAt.Equal(expires) ||
			p.Material.LocalOuter != c.Intent.Material.RemoteOuter || p.Material.RemoteOuter != c.Intent.Material.LocalOuter {
			t.Fatal("probe did not carry the opposite end's original prepared evidence")
		}
	}
	for i := range s.Acks {
		ack := wire.GREACK{GREIdentity: s.identity(i), Phase: wire.GREProbed, ExpiresAt: &expires}
		if err := s.accept(ack, now); err != nil {
			t.Fatal(err)
		}
	}
	act, err := s.progress(now)
	if err != nil || len(act.Commands) != 2 || act.Commands[0].PeerProof == nil || act.Commands[0].PeerProof.ACK.Phase != wire.GREProbed {
		t.Fatalf("activate did not carry peer probe evidence: %v", err)
	}
	if _, err := s.peerProof(0, expires); !errors.Is(err, ErrGREMaterialChanged) {
		t.Fatalf("expired proof was replayed: %v", err)
	}
	s.Generations.To = uuid.New()
	if _, err := s.peerProof(0, now); !errors.Is(err, ErrGREMaterialChanged) {
		t.Fatalf("old generation proof was replayed: %v", err)
	}
}

type greProofFixture struct {
	*fakeGREAgents
	facts   map[uuid.UUID]fleet.CascadeCapability
	bundles []wire.GREProofBundle
}

func (t *greProofFixture) GRECascadeCapabilities(context.Context, []uuid.UUID) (map[uuid.UUID]fleet.CascadeCapability, error) {
	return t.facts, nil
}
func (t *greProofFixture) AdmitGREProof(_ context.Context, node uuid.UUID, bundle wire.GREProofBundle, _ time.Time) error {
	if node != bundle.NodeID || t.agents[node] == nil || t.agents[node].generation != bundle.Generation {
		return errors.New("incorrect synthetic proof target")
	}
	t.bundles = append(t.bundles, bundle)
	return nil
}

func checkGRELegacyProofCleanupPostgres(t *testing.T, w *Writer, prior GREAllocation) {
	t.Helper()
	ctx := t.Context()
	q := sqlcgen.New(w.db)
	row, err := q.FindGREAllocation(ctx, prior.LinkID)
	if err != nil {
		t.Fatal(err)
	}
	// The reference scenario has already withdrawn this logical link. Finish
	// durably, then use the next material revision for the legacy sample.
	gens := GREGenerations{From: uuid.New(), To: uuid.New()}
	now := time.Now().UTC()
	existing, err := w.ResumeGREAttempt(ctx, prior.LinkID, gens, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, command := range existing.Commands {
		if _, err := w.AcceptGREACK(ctx, command.NodeID, wire.GREACK{GREIdentity: command.GREIdentity, Phase: wire.GRERemoved}, now); err != nil {
			t.Fatal(err)
		}
	}
	row, err = q.FindGREAllocation(ctx, prior.LinkID)
	if err != nil {
		t.Fatal(err)
	}
	row, err = q.ReviseGREPair(ctx, sqlcgen.ReviseGREPairParams{LinkID: row.LinkID, ExpectedRevision: row.Revision,
		FromOuter: row.FromOuter, ToOuter: row.ToOuter, Mtu: row.Mtu})
	if err != nil {
		t.Fatal(err)
	}
	a := greAllocation(row)
	transport := &greProofFixture{
		fakeGREAgents: &fakeGREAgents{agents: map[uuid.UUID]*fakeGREAgent{
			a.From: {generation: gens.From}, a.To: {generation: gens.To},
		}},
		facts: map[uuid.UUID]fleet.CascadeCapability{
			a.From: {GRETunnelV1: true, GREApplyV1: true, GRERenewalV1: true, Engines: []string{"singbox"}, ChainEngine: "singbox"},
			a.To:   {GRETunnelV1: true, GREApplyV1: true, Engines: []string{"singbox"}, ChainEngine: "singbox"},
		},
	}
	if _, err := w.RunGRELinkWithProof(ctx, transport, a.LinkID); !errors.Is(err, ErrGREMaterialChanged) || len(transport.bundles) != 0 {
		t.Fatalf("peer without renewal capability admitted work: %v", err)
	}
	started, err := w.StartGREAttempt(ctx, a.LinkID, uuid.New(), a.Revision, gens, now)
	if err != nil || len(started.Commands) != 2 {
		t.Fatalf("start legacy proof fixture: %v", err)
	}
	// Model a legacy persisted record, already in probe but without the
	// completed ACK pair. It may not be resumed as traffic work.
	_, err = w.db.Exec(ctx, "UPDATE panel.gre_attempts SET state = (state - 'Prepared' - 'Probed') || jsonb_build_object('Phase', 'probe') WHERE link_id = $1", a.LinkID)
	if err != nil {
		t.Fatal(err)
	}
	restarted := NewWriter(w.db, WriterDependencies{})
	progress, err := restarted.RunGRELinkWithProof(ctx, transport, a.LinkID)
	if err != nil || progress.Phase != wire.GRERemoved || progress.Ready || len(transport.bundles) != 2 {
		t.Fatalf("legacy attempt did not withdraw both endpoints: phase=%s, proofs=%d, err=%v", progress.Phase, len(transport.bundles), err)
	}
	for _, bundle := range transport.bundles {
		if len(bundle.Intents) != 1 || !bundle.Intents[0].Intent.RemoveOnly || len(bundle.Peers) != 0 {
			t.Fatal("cleanup emitted a traffic proof")
		}
	}
}
