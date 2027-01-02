package cascades

import (
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func checkGRECoordinatorPostgres(t *testing.T, w *Writer, allocation GREAllocation) {
	t.Helper()
	ctx := t.Context()
	now := time.Now().UTC()
	attempt := uuid.New()
	gens := GREGenerations{From: uuid.New(), To: uuid.New()}
	progress, err := w.StartGREAttempt(ctx, allocation.LinkID, attempt, allocation.Revision, gens, now)
	if err != nil || progress.Phase != wire.GREPrepare || len(progress.Commands) != 2 || progress.Ready {
		t.Fatalf("start: %+v %v", progress, err)
	}
	expires := now.Add(25 * time.Second)
	ack := func(cmd GREDispatch, phase wire.GREPhase) wire.GREACK {
		result := wire.GREACK{GREIdentity: cmd.GREIdentity, Phase: phase}
		if phase != wire.GRERemoved {
			result.ExpiresAt = &expires
		}
		return result
	}
	accept := func(receipt wire.GREACK) GREProgress {
		t.Helper()
		result, err := w.AcceptGREACK(ctx, receipt.NodeID, receipt, now)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}

	left := ack(progress.Commands[0], wire.GREPrepared)
	right := ack(progress.Commands[1], wire.GREPrepared)
	if _, err := w.AcceptGREACK(ctx, right.NodeID, left, now); !errors.Is(err, ErrInvalidWrite) {
		t.Fatalf("unmatched mTLS node: %v", err)
	}
	for _, invalid := range []struct {
		phase  wire.GREPhase
		expiry *time.Time
		want   error
	}{
		{wire.GREActivated, &expires, ErrGREMaterialChanged},
		{wire.GREPrepared, nil, ErrInvalidWrite},
		{wire.GREPrepared, new(now), ErrInvalidWrite},
		{wire.GREPrepared, new(now.Add(wire.GREProofLifetime + time.Second)), ErrInvalidWrite},
	} {
		bad := left
		bad.Phase, bad.ExpiresAt = invalid.phase, invalid.expiry
		if _, err := w.AcceptGREACK(ctx, bad.NodeID, bad, now); !errors.Is(err, invalid.want) {
			t.Fatalf("wrong phase or expiry accepted: %v", err)
		}
	}
	if p := accept(left); p.Phase != wire.GREPrepare || len(p.Commands) != 1 || p.Ready {
		t.Fatal("first ACK advanced to probe")
	}
	if p := accept(left); len(p.Commands) != 1 || p.Commands[0].NodeID != right.NodeID {
		t.Fatal("replayed ACK counted as second end")
	}
	changed := left
	later := expires.Add(time.Second)
	changed.ExpiresAt = &later
	if _, err := w.AcceptGREACK(ctx, changed.NodeID, changed, now); !errors.Is(err, ErrGREMaterialChanged) {
		t.Fatalf("replayed ACK extended ExpiresAt: %v", err)
	}
	restarted := NewWriter(w.db, WriterDependencies{})
	pending, err := restarted.ResumeGREAttempt(ctx, allocation.LinkID, gens, expires.Add(-time.Second))
	if err != nil || len(pending.Commands) != 1 || pending.Commands[0].NodeID != right.NodeID ||
		!pending.Commands[0].Intent.ValidUntil.Equal(progress.Commands[1].Intent.ValidUntil) ||
		!pending.Commands[0].Deadline.Equal(progress.Commands[1].Deadline) {
		t.Fatalf("lost persisted first ACK: %+v %v", pending, err)
	}
	probe := accept(right)
	if probe.Phase != wire.GREProbe || len(probe.Commands) != 2 {
		t.Fatal("both prepared ACKs did not open probe")
	}
	if _, err := w.AcceptGREACK(ctx, left.NodeID, left, now); !errors.Is(err, ErrGREMaterialChanged) {
		t.Fatalf("late phase ACK: %v", err)
	}
	probed := ack(probe.Commands[0], wire.GREProbed)
	forged := probed
	forged.Generation = uuid.New()
	if _, err := w.AcceptGREACK(ctx, forged.NodeID, forged, now); !errors.Is(err, ErrGREMaterialChanged) {
		t.Fatalf("wrong generation ACK: %v", err)
	}
	if p := accept(probed); p.Phase != wire.GREProbe || p.Ready {
		t.Fatal("one probed end should not activate")
	}
	activate := accept(ack(probe.Commands[1], wire.GREProbed))
	if activate.Phase != wire.GREActivate || len(activate.Commands) != 2 {
		t.Fatal("two probed ends were not ready for activation")
	}
	one := accept(ack(activate.Commands[0], wire.GREActivated))
	if one.Ready || len(one.Commands) != 1 {
		t.Fatal("partial activation was reported ready")
	}

	nextGeneration := GREGenerations{From: gens.From, To: uuid.New()}
	cleanup, err := restarted.ResumeGREAttempt(ctx, allocation.LinkID, nextGeneration, now.Add(time.Second))
	if err != nil || cleanup.Ready || cleanup.Phase != wire.GRERemove || len(cleanup.Commands) != 2 ||
		cleanup.Commands[0].Revision == activate.Commands[0].Revision {
		t.Fatalf("generation change did not fence the pair: %+v %v", cleanup, err)
	}
	if _, err := w.AcceptGREACK(ctx, activate.Commands[1].NodeID, ack(activate.Commands[1], wire.GREActivated), now); !errors.Is(err, ErrGREMaterialChanged) {
		t.Fatalf("old activation still accepted: %v", err)
	}
	badRemove := ack(cleanup.Commands[0], wire.GRERemoved)
	badRemove.ExpiresAt = &expires
	if _, err := w.AcceptGREACK(ctx, badRemove.NodeID, badRemove, now); !errors.Is(err, ErrInvalidWrite) {
		t.Fatalf("remove ACK with lease accepted: %v", err)
	}
	if p := accept(ack(cleanup.Commands[0], wire.GRERemoved)); p.Phase != wire.GRERemove || len(p.Commands) != 1 {
		t.Fatal("only one removal was acknowledged")
	}
	if p := accept(ack(cleanup.Commands[1], wire.GRERemoved)); p.Phase != wire.GRERemoved || p.Ready {
		t.Fatal("cleanup barrier did not close")
	}
	rows, err := NewDBStore(w.db).GREAllocations(ctx, allocation.CascadeID)
	if err != nil || len(rows) != 1 || !rows[0].Withdrawn || rows[0].Revision != allocation.Revision+1 {
		t.Fatalf("coordinator fence was not persisted on the allocation: %v", err)
	}

	// Renew the same material at a higher revision. An expired unacknowledged
	// attempt must also schedule removal for both nodes.
	row, err := NewDBStore(w.db).queries.CascadeByID(ctx, allocation.CascadeID)
	if err != nil {
		t.Fatal(err)
	}
	intent := GREPairIntent{From: allocation.From, To: allocation.To,
		FromOuter: netip.MustParseAddr(allocation.FromOuter), ToOuter: netip.MustParseAddr(allocation.ToOuter), MTU: int(allocation.MTU)}
	renewed, err := w.ReconcileGREMaterials(ctx, allocation.CascadeID, row.UpdatedAt, rows, []GREPairIntent{intent})
	if err != nil || len(renewed) != 1 {
		t.Fatalf("renew allocation: %v", err)
	}
	again := uuid.New()
	if _, err := w.StartGREAttempt(ctx, allocation.LinkID, again, renewed[0].Revision, nextGeneration, now); err != nil {
		t.Fatal(err)
	}
	expired, err := restarted.ResumeGREAttempt(ctx, allocation.LinkID, nextGeneration, now.Add(wire.GREProofLifetime))
	if err != nil || expired.Ready || len(expired.Commands) != 2 || expired.Phase != wire.GRERemove {
		t.Fatalf("timeout did not close both sides: %+v %v", expired, err)
	}
}

func TestGRERemoveWindowRenewsOnlyCleanup(t *testing.T) {
	now := time.Date(2026, time.December, 18, 8, 0, 0, 0, time.UTC)
	a := GREAllocation{LinkID: uuid.New(), From: uuid.New(), To: uuid.New(), FromOuter: "192.0.2.1",
		ToOuter: "192.0.2.2", Slot: 1, MTU: 1400, Revision: 17}
	state := greAttemptState{
		ID: uuid.New(), Allocation: a, Revision: 18, Phase: wire.GRERemove,
		Generations: GREGenerations{From: uuid.New(), To: uuid.New()},
		Deadline:    now.Add(-time.Second), IntentUntil: now.Add(-time.Second),
	}
	first, err := state.progress(now)
	if err != nil || len(first.Commands) != 2 || first.Ready {
		t.Fatalf("first cleanup: %+v %v", first, err)
	}
	original := first.Commands[0]
	repeated, err := state.progress(now.Add(time.Second))
	if err != nil || len(repeated.Commands) != 2 || repeated.Commands[0] != original {
		t.Fatalf("unexpired cleanup window changed: %v", err)
	}
	later := now.Add(31 * time.Second)
	late := wire.GREACK{GREIdentity: original.GREIdentity, Phase: wire.GRERemoved}
	if err := state.accept(late, later); !errors.Is(err, ErrGREMaterialChanged) {
		t.Fatalf("expired cleanup ACK accepted before renewal: %v", err)
	}
	renewed, err := state.progress(later)
	if err != nil || len(renewed.Commands) != 2 || renewed.Ready {
		t.Fatalf("expired cleanup did not renew: %+v %v", renewed, err)
	}
	next := renewed.Commands[0]
	if next.GREIdentity != original.GREIdentity || next.Intent.Material != original.Intent.Material ||
		next.Command != wire.GRERemove || !next.Intent.RemoveOnly ||
		!next.Intent.ValidUntil.After(original.Intent.ValidUntil) || next.Intent.ValidUntil.Sub(later) != 30*time.Second ||
		!state.IntentUntil.Equal(now.Add(-time.Second)) || !state.Deadline.Equal(now.Add(-time.Second)) {
		t.Fatal("cleanup renewal changed identity, material, phase or traffic lease")
	}
}
