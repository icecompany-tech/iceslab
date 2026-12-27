package nativegre

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"testing"
	"time"
)

func TestLinuxNFTCheckProbeFenceStaged(t *testing.T) {
	for _, tc := range []struct {
		name string
		side Side
	}{{"entry", EntrySide}, {"exit", ExitSide}} {
		t.Run(tc.name, func(t *testing.T) {
			s := newProbeFenceFixture(t, tc.side)
			link := s.fence.link
			s.fence.link = func(ctx context.Context, owner Owner, tunnel Tunnel) (int, error) {
				if s.fence.mu.TryLock() {
					s.fence.mu.Unlock()
					t.Fatal("fence mutex was not held during verification")
				}
				return link(ctx, owner, tunnel)
			}
			got, err := s.check(t)
			if err != nil || got != (ProbeWitness{TableHandle: 19, InterfaceIndex: 12}) {
				t.Fatalf("valid staged witness: %+v, %v", got, err)
			}
		})
	}
}

func TestLinuxNFTCheckProbeFenceRejectsUncertainState(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*probeFenceFixture)
	}{
		{"lost receipt", func(s *probeFenceFixture) { delete(s.fence.receipts, s.drawing.Fence.Owner.Slot) }},
		{"missing table", func(s *probeFenceFixture) { delete(s.nft.tables, s.nft.target) }},
		{"foreign table marker", func(s *probeFenceFixture) {
			s.changeTable(func(table *nftFakeTable) { table.marker = "foreign" })
		}},
		{"foreign capsule owner", func(s *probeFenceFixture) {
			s.changeTable(func(table *nftFakeTable) { table.cap.Plan.Owner.AttemptID = testID(82) })
		}},
		{"replaced table with identical rules", func(s *probeFenceFixture) {
			s.changeTable(func(table *nftFakeTable) { table.handle++ })
		}},
		{"changed live rule", func(s *probeFenceFixture) {
			s.changeTable(func(table *nftFakeTable) { table.tamper = true })
		}},
		{"owner generation no longer current", func(s *probeFenceFixture) { s.fence.local.Generation = testID(83) }},
		{"incoherent local drawing", func(s *probeFenceFixture) { s.drawing.Netlink.Owner.AttemptID = testID(84) }},
		{"invalid route geometry", func(s *probeFenceFixture) { s.drawing.Netlink.Routes[0].Metric++ }},
		{"invalid fence geometry", func(s *probeFenceFixture) { s.drawing.Fence.TCPMSS-- }},
		{"expired fence", func(s *probeFenceFixture) { *s.now = s.drawing.Fence.ValidUntil }},
		{"tunnel verifier refused", func(s *probeFenceFixture) {
			s.fence.link = func(context.Context, Owner, Tunnel) (int, error) { return 0, ErrNativeGREConflict }
		}},
		{"tunnel index collides with underlay", func(s *probeFenceFixture) {
			s.fence.link = func(context.Context, Owner, Tunnel) (int, error) { return s.drawing.Fence.Tunnel.UnderlayIndex, nil }
		}},
		{"nft resolves a different tunnel index", func(s *probeFenceFixture) {
			s.fence.link = func(context.Context, Owner, Tunnel) (int, error) { return 13, nil }
		}},
		{"table changed during tunnel verification", func(s *probeFenceFixture) {
			s.fence.link = func(context.Context, Owner, Tunnel) (int, error) {
				s.changeTable(func(table *nftFakeTable) { table.handle++ })
				return 12, nil
			}
		}},
		{"deadline elapsed during tunnel verification", func(s *probeFenceFixture) {
			s.fence.link = func(context.Context, Owner, Tunnel) (int, error) {
				*s.now = s.drawing.Fence.ValidUntil
				return 12, nil
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newProbeFenceFixture(t, ExitSide)
			tc.change(s)
			got, err := s.check(t)
			if err == nil || got != (ProbeWitness{}) {
				t.Fatalf("unreliable staged witness: %+v, %v", got, err)
			}
		})
	}
}

func TestLinuxNFTCheckProbeFenceRejectsAcknowledgedOpenFence(t *testing.T) {
	s := newProbeFenceFixture(t, EntrySide)
	plan := s.drawing.Fence
	s.nft.next = nftFakeTable{
		cap:    nftCapsule{Plan: plan, State: nftOpened, IfIndex: 12, Cutoff: plan.ValidUntil.Truncate(time.Second)},
		handle: 20, marker: s.fence.tableMarker(), lease: true,
	}
	if err := s.fence.OpenOwned(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	if got, err := s.check(t); got != (ProbeWitness{}) || !errors.Is(err, ErrNativeGREConflict) {
		t.Fatalf("open fence was accepted for a closed probe: %+v, %v", got, err)
	}
}

type probeFenceFixture struct {
	fence   *LinuxNFTFence
	nft     *nftFake
	drawing Drawing
	now     *time.Time
}

func newProbeFenceFixture(t *testing.T, side Side) *probeFenceFixture {
	t.Helper()
	fence, nft, plan, now := nftFixture(t, side)
	f := testFixture()
	local, peer := f.entry, f.exit
	if side == ExitSide {
		local, peer = peer, local
	}
	drawing, err := Compile(f.plan, f.pair, local, peer.Claims, f.now)
	if err != nil {
		t.Fatal(err)
	}
	nft.next = nftFakeTable{cap: nftCapsule{Plan: plan, State: nftStaged}, handle: 19, marker: fence.tableMarker()}
	if err := fence.FenceClosed(t.Context(), plan); err != nil {
		t.Fatal(err)
	}
	return &probeFenceFixture{fence: fence, nft: nft, drawing: drawing, now: now}
}

func (s *probeFenceFixture) changeTable(change func(*nftFakeTable)) {
	table := s.nft.tables[s.nft.target]
	change(&table)
	s.nft.tables[s.nft.target] = table
}

func (s *probeFenceFixture) check(t *testing.T) (ProbeWitness, error) {
	t.Helper()
	writes, receipts := len(s.nft.writes), maps.Clone(s.fence.receipts)
	got, err := s.fence.CheckProbeFence(t.Context(), s.drawing)
	if len(s.nft.writes) != writes || !reflect.DeepEqual(receipts, s.fence.receipts) {
		t.Fatal("probe witness modified the fence or its receipts")
	}
	return got, err
}
