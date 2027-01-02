package nativegre

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestLinuxNFTFenceOpenProbed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *probeFenceFixture)
		ok     bool
	}{
		{name: "staged witness opens", ok: true},
		{name: "new acknowledged staged table has another handle", change: func(t *testing.T, s *probeFenceFixture) {
			next := s.nft.tables[s.nft.target]
			next.handle++
			delete(s.nft.tables, s.nft.target)
			s.nft.next = next
			if err := s.fence.FenceClosed(t.Context(), s.drawing.Fence); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "live tunnel index replaced", change: func(_ *testing.T, s *probeFenceFixture) {
			s.fence.link = func(context.Context, Owner, Tunnel) (int, error) { return 13, nil }
		}},
		{name: "staged receipt lost", change: func(_ *testing.T, s *probeFenceFixture) {
			delete(s.fence.receipts, s.drawing.Fence.Owner.Slot)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newProbeFenceFixture(t, ExitSide)
			ctx, plan := t.Context(), s.drawing.Fence
			before, err := s.fence.CheckProbeFence(ctx, s.drawing)
			if err != nil || before != (ProbeWitness{TableHandle: 19, InterfaceIndex: 12}) {
				t.Fatalf("could not establish the staged witness: %+v, %v", before, err)
			}
			if tc.change != nil {
				tc.change(t, s)
			}
			s.nft.next = openedProbeCommitTable(s, 21)
			writes := len(s.nft.writes)
			err = s.fence.OpenProbed(ctx, plan, before)
			if !tc.ok {
				if !errors.Is(err, ErrNativeGREConflict) || len(s.nft.writes) != writes {
					t.Fatalf("stale witness reached the opening transaction: %v", err)
				}
				return
			}
			if err != nil || len(s.nft.writes) != writes+1 ||
				!strings.HasPrefix(s.nft.writes[writes], "delete table inet handle 19\n") ||
				!strings.Contains(s.nft.writes[writes], "lease { 12 timeout ") {
				t.Fatalf("opening was not bound to the witnessed table and interface: %v", err)
			}
			if err := s.fence.CheckOpen(ctx, plan); err != nil {
				t.Fatalf("opened receipt cannot be verified: %v", err)
			}
		})
	}
}

func TestLinuxNFTFenceCheckOpenRejectsReplacementOrLostReceipt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*probeFenceFixture)
	}{
		{name: "replacement with identical opened rules", change: func(s *probeFenceFixture) {
			s.changeTable(func(table *nftFakeTable) { table.handle++ })
		}},
		{name: "opened receipt lost", change: func(s *probeFenceFixture) {
			delete(s.fence.receipts, s.drawing.Fence.Owner.Slot)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newProbeFenceFixture(t, EntrySide)
			ctx, plan := t.Context(), s.drawing.Fence
			w, err := s.fence.CheckProbeFence(ctx, s.drawing)
			if err != nil {
				t.Fatal(err)
			}
			s.nft.next = openedProbeCommitTable(s, 21)
			if err := s.fence.OpenProbed(ctx, plan, w); err != nil {
				t.Fatal(err)
			}
			if err := s.fence.CheckOpen(ctx, plan); err != nil {
				t.Fatalf("matching opened receipt rejected: %v", err)
			}
			writes := len(s.nft.writes)
			tc.change(s)
			for _, replay := range []func(context.Context, FencePlan) error{s.fence.CheckOpen, s.fence.OpenOwned} {
				if err := replay(ctx, plan); !errors.Is(err, ErrNativeGREConflict) || len(s.nft.writes) != writes {
					t.Fatalf("unacknowledged opened table passed replay or was modified: %v", err)
				}
			}
		})
	}
}

func TestLinuxNFTFenceRecoveryClosesWithoutOpenedReceipt(t *testing.T) {
	s := newProbeFenceFixture(t, ExitSide)
	ctx, plan := t.Context(), s.drawing.Fence
	w, err := s.fence.CheckProbeFence(ctx, s.drawing)
	if err != nil {
		t.Fatal(err)
	}
	s.nft.next = openedProbeCommitTable(s, 21)
	if err := s.fence.OpenProbed(ctx, plan, w); err != nil {
		t.Fatal(err)
	}
	local := s.fence.local
	local.Generation = testID(84)
	restarted, err := NewLinuxNFTFence(local, s.fence.id, s.nft, s.fence.link)
	if err != nil {
		t.Fatal(err)
	}
	s.nft.next = nftFakeTable{cap: nftCapsule{Plan: plan, State: nftSpent}, handle: 22, marker: restarted.tableMarker()}
	writes := len(s.nft.writes)
	if err := restarted.FenceForRecovery(ctx, local, restarted.id); err != nil || len(s.nft.writes) != writes+1 ||
		s.nft.tables[s.nft.target].cap.State != nftSpent || s.nft.tables[s.nft.target].lease {
		t.Fatalf("restart did not close the previous generation without its receipt: %v", err)
	}
}

func openedProbeCommitTable(s *probeFenceFixture, handle uint64) nftFakeTable {
	plan := s.drawing.Fence
	return nftFakeTable{
		cap:    nftCapsule{Plan: plan, State: nftOpened, IfIndex: 12, Cutoff: plan.ValidUntil.Truncate(time.Second)},
		handle: handle, marker: s.fence.tableMarker(), lease: true,
	}
}
