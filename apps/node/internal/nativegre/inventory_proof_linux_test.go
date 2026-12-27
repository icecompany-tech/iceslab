package nativegre

import (
	"context"
	"testing"
	"time"
)

func TestLinuxInventoryOwnership(t *testing.T) {
	for _, side := range []Side{EntrySide, ExitSide} {
		name := "entry"
		if side == ExitSide {
			name = "exit"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			routes, r, plan := rpdbFixture(t, side)
			fence, nft, policy, now := nftFixture(t, side)
			fence.id = routes.id
			nft.target = fence.tableName(plan.Owner.LinkID)
			index := 92
			fence.link = func(context.Context, Owner, Tunnel) (int, error) { return index, nil }
			d := Drawing{Netlink: plan, Fence: policy}
			check := func(phase Phase, want bool) {
				t.Helper()
				writes := len(r.writes)
				err := CheckLinuxInventoryOwner(ctx, routes, fence, d, phase)
				if (err == nil) != want || len(r.writes) != writes || len(nft.writes) != 0 {
					t.Fatalf("unexpected ownership proof for %d: %v", phase, err)
				}
			}
			check(Prepared, false)
			table := nftFakeTable{cap: nftCapsule{Plan: policy, State: nftStaged}, handle: 1, marker: fence.tableMarker()}
			nft.tables[nft.target] = table
			check(Prepared, false)
			if err := routes.PrepareOwnedRoutes(ctx, plan, index); err != nil {
				t.Fatal(err)
			}
			check(Prepared, true)
			check(Opening, false)
			check(Active, false)
			table.cap.State, table.cap.IfIndex, table.cap.Cutoff = nftOpened, index, policy.ValidUntil.Truncate(time.Second)
			table.lease = true
			nft.tables[nft.target] = table
			check(Active, true)
			check(Prepared, false)
			r.badTunnel = true
			check(Active, false)
			r.badTunnel = false
			table.tamper = true
			nft.tables[nft.target] = table
			check(Active, false)
			table.tamper = false
			table.lease = false
			nft.tables[nft.target] = table
			check(Active, false)
			table.lease = true
			nft.tables[nft.target] = table
			index++
			check(Active, false)
			index--
			claim := routes.owned[plan.Owner.Slot]
			pending := claim.projection[0]
			claim.pendingDelete = &pending
			check(Active, false)
			if claim.pendingDelete == nil {
				t.Fatal("observation cleared an uncertain deletion")
			}
			claim.pendingDelete = nil
			delete(r.objects, pending)
			check(Active, false)
			r.objects[pending] = struct{}{}
			delete(routes.owned, plan.Owner.Slot)
			check(Active, false)
			routes.owned[plan.Owner.Slot] = claim
			check(Active, true)
			saved := routes.authority
			routes.authority = func(c context.Context, e Endpoint, id JournalIdentity, p NetlinkPlan, i int, a RPDBAction) (func(), error) {
				release, err := saved(c, e, id, p, i, a)
				table.handle++
				nft.tables[nft.target] = table
				return release, err
			}
			check(Active, false)
			routes.authority = saved
			check(Active, true)
			*now = policy.ValidUntil
			check(Active, false)
		})
	}
}
