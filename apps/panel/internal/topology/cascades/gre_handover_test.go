package cascades

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestGREHandoverStatePreparesWithoutClosingIncumbent(t *testing.T) {
	now := time.Date(2026, time.December, 18, 0, 0, 0, 0, time.UTC)
	oldEnd := now.Add(10 * time.Second)
	a := GREAllocation{CascadeID: uuid.New(), LinkID: uuid.New(), From: uuid.New(), To: uuid.New(),
		FromOuter: "198.51.100.10", ToOuter: "198.51.100.20", Slot: 9, MTU: 1400, Revision: 8}
	gens := GREGenerations{From: uuid.New(), To: uuid.New()}
	active := greAttemptState{ID: uuid.New(), Allocation: a, Revision: a.Revision, Generations: gens,
		Phase: wire.GREActivated, Deadline: oldEnd, IntentUntil: oldEnd}
	for i := range active.Acks {
		active.Acks[i] = &wire.GREACK{GREIdentity: active.identity(i), Phase: wire.GREActivated, ExpiresAt: &oldEnd}
	}
	h, err := planGREHandover(a, active, gens, uuid.New(), 11, now)
	if err != nil || h.Candidate.Revision != 12 || h.Candidate.Allocation.Slot != a.Slot {
		t.Fatalf("stage GRE successor: %v", err)
	}
	withoutSwitch := active
	withoutSwitch.Handover = &h
	withoutSwitch.invalidateHandover(now)
	if !withoutSwitch.Deadline.Equal(oldEnd) {
		t.Fatal("uncommitted stage revoked incumbent")
	}
	for _, stage := range []wire.GREPhase{wire.GREPrepared, wire.GREProbed, wire.GREActivated} {
		for side := range 2 {
			identity := h.Candidate.identity(side)
			until := h.Candidate.Deadline
			receipt := wire.GREACK{GREIdentity: identity, Phase: stage, ExpiresAt: &until}
			if stage == wire.GREActivated {
				if err := h.markActivation(a, active, gens, identity.NodeID, now); err != nil {
					t.Fatal(err)
				}
				ambiguousSwitch := active
				ambiguousSwitch.Handover = &h
				ambiguousSwitch.invalidateHandover(now)
				if !ambiguousSwitch.Deadline.Equal(now) || !ambiguousSwitch.IntentUntil.Equal(oldEnd) {
					t.Fatal("ambiguous switch did not preserve original lease cap and revoke selection")
				}
			}
			if err := h.accept(identity.NodeID, receipt, now); err != nil {
				t.Fatal(err)
			}
			if stage != wire.GREActivated || side == 0 {
				if _, err := h.promoted(a, active, gens, now); !errors.Is(err, ErrGREMaterialChanged) {
					t.Fatalf("successor visible before both live ACKs: %v", err)
				}
			}
		}
	}
	updated, err := h.promoted(a, active, gens, now)
	if err != nil || updated.Revision != 12 || !updated.IntentUntil.Equal(now.Add(wire.GREProofLifetime)) ||
		!active.Deadline.Equal(oldEnd) {
		t.Fatalf("validated successor promotion: %v", err)
	}
	changed := gens
	changed.To = uuid.New()
	if _, err := h.promoted(a, active, changed, now); !errors.Is(err, ErrGREMaterialChanged) {
		t.Fatalf("promotion accepted stale generation: %v", err)
	}
	if _, err := h.promoted(a, active, gens, oldEnd); !errors.Is(err, ErrGREMaterialChanged) {
		t.Fatalf("promotion accepted after overlap expired: %v", err)
	}
}
