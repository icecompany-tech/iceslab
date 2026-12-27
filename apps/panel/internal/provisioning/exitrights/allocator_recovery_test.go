package exitrights

import (
	"errors"
	"fmt"
	"slices"
	"testing"
)

func seededSharedPool(t *testing.T, users int) (*Allocator, []Candidate, []Request) {
	t.Helper()
	candidates := make([]Candidate, 4)
	for i := range candidates {
		candidates[i] = testCandidate(fmt.Sprintf("ip-%d", i), "pool", ScopeShared)
	}
	a, err := NewAllocator(candidates)
	if err != nil {
		t.Fatal(err)
	}
	requests := make([]Request, users)
	for i := range requests {
		requests[i] = testSharedRequest(fmt.Sprintf("user-%03d", i), "pool", "base")
		requests[i].SquadID = "team"
		if _, err := a.Assign(requests[i]); err != nil {
			t.Fatal(err)
		}
	}
	return a, candidates, requests
}

func TestIP03RestoreAndRecoverOnlyFailedAddress(t *testing.T) {
	original, candidates, requests := seededSharedPool(t, 300)
	saved := original.Assignments()
	slices.Reverse(candidates)
	slices.Reverse(requests)
	a, err := RestoreAllocator(candidates, saved, requests)
	if err != nil || !slices.Equal(a.Assignments(), saved) {
		t.Fatalf("restart reshuffled assignments: %v", err)
	}
	for _, c := range candidates {
		if a.Load(c.ID) != 75 {
			t.Fatal("incorrect restored load")
		}
	}
	for _, r := range requests {
		for _, protocol := range []string{"xray", "hy2", "tuic"} {
			r.Protocol = protocol
			if _, err := a.Assign(r); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !slices.Equal(a.Assignments(), saved) {
		t.Fatal("multiple entrances consumed extra slots")
	}
	failed := candidates[0]
	if _, err := a.PreviewSharedRecovery(failed.ID, requests); !errors.Is(err, ErrConflict) {
		t.Fatal("healthy address targeted")
	}
	if err := a.SetSharedHealth(failed.ID, failed.PublicIP, false); err != nil {
		t.Fatal(err)
	}
	oldPlan, err := a.PreviewSharedRecovery(failed.ID, requests)
	if err != nil || len(oldPlan.Moves()) != 75 {
		t.Fatal("failed to preview before restart")
	}
	down := slices.Clone(candidates)
	down[0].Healthy = false
	a, err = RestoreAllocator(down, a.Assignments(), requests)
	if err != nil || !slices.Equal(a.Assignments(), saved) {
		t.Fatalf("failed restart with one unavailable shared IP: %v", err)
	}
	if err := a.ApplySharedRecovery(oldPlan, requests); !errors.Is(err, ErrConflict) {
		t.Fatal("pre-restart recovery plan remained live")
	}
	probe := testSharedRequest("new-user", "pool", "base")
	got, err := a.Assign(probe)
	if err != nil || got.CandidateID == failed.ID || !a.Release(probe) {
		t.Fatal("failed IP must be unavailable to new users")
	}
	plan, err := a.PreviewSharedRecovery(failed.ID, requests)
	if err != nil || !slices.Equal(plan.Moves(), oldPlan.Moves()) || len(plan.Moves()) != 75 || !slices.Equal(a.Assignments(), saved) {
		t.Fatalf("invalid preview: %v", err)
	}
	for _, c := range candidates {
		if a.Load(c.ID) != 75 {
			t.Fatal("preview changed occupancy")
		}
	}
	lost := map[string]bool{}
	for _, m := range plan.Moves() {
		if m.Before.CandidateID != failed.ID || m.After.CandidateID == failed.ID || m.After.ID != m.Before.ID {
			t.Fatal("incorrect migration scope")
		}
		lost[m.Before.UserID] = true
	}
	var affected []Request
	for _, r := range requests {
		if lost[r.UserID] {
			affected = append(affected, r)
			if _, err := a.Assign(r); !errors.Is(err, ErrUnavailable) {
				t.Fatal("ordinary retry bypassed preview")
			}
		}
	}
	copyOfMoves := plan.Moves()
	copyOfMoves[0].After.CandidateID = "foreign"
	slices.Reverse(affected)
	if err := a.ApplySharedRecovery(plan, affected); err != nil {
		t.Fatal(err)
	}
	after := a.Assignments()
	if len(after) != 300 || a.Load(failed.ID) != 0 {
		t.Fatal("lost or duplicate assignments")
	}
	for i, row := range saved {
		if row.CandidateID != failed.ID && after[i] != row {
			t.Fatal("healthy assignment changed")
		}
		if row.ID != after[i].ID || after[i].CandidateID == failed.ID || after[i].CandidateID == "foreign" {
			t.Fatal("assignment identity changed")
		}
	}
	for _, c := range candidates[1:] {
		if a.Load(c.ID) != 100 {
			t.Fatal("hard cap not reached exactly")
		}
	}
	if err := a.ApplySharedRecovery(plan, affected); !errors.Is(err, ErrConflict) {
		t.Fatal("old approval replayed")
	}
	empty, err := a.PreviewSharedRecovery(failed.ID, nil)
	if err != nil || len(empty.Moves()) != 0 {
		t.Fatal("repeat failure moved healthy users")
	}
	if _, err := a.Assign(testSharedRequest("overflow", "pool", "base")); !errors.Is(err, ErrCapacity) {
		t.Fatalf("overbooked healthy addresses: %v", err)
	}
	if err := a.SetSharedHealth(failed.ID, failed.PublicIP, true); err != nil {
		t.Fatal(err)
	}
	for _, r := range requests {
		if _, err := a.Assign(r); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(after, a.Assignments()) {
		t.Fatal("address return reshuffled healthy clients")
	}
	for i := 300; i < 400; i++ {
		r := testSharedRequest(fmt.Sprintf("user-%03d", i), "pool", "base")
		requests = append(requests, r)
		if _, err := a.Assign(r); err != nil {
			t.Fatal(err)
		}
	}
	restarted, err := RestoreAllocator(candidates, a.Assignments(), requests)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.Assign(testSharedRequest("401", "pool", "base")); !errors.Is(err, ErrCapacity) {
		t.Fatal("401st user accepted")
	}
	before := restarted.Assignments()
	if err := restarted.SetSharedHealth(failed.ID, failed.PublicIP, false); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.PreviewSharedRecovery(failed.ID, requests); !errors.Is(err, ErrCapacity) || !slices.Equal(before, restarted.Assignments()) {
		t.Fatal("insufficient capacity changed assignments")
	}
}

func TestIP03RestoreRejectsInvalidCheckpointsAtomically(t *testing.T) {
	a, candidates, requests := seededSharedPool(t, 8)
	saved := a.Assignments()
	for _, name := range []string{"duplicate", "duplicate request", "id", "user", "pool", "node", "public IP", "group", "squad", "product", "scope", "priority", "foreign candidate", "capacity", "unconfirmed", "conflict", "denied", "missing request", "ambiguous key"} {
		t.Run(name, func(t *testing.T) {
			rows, cs, rs := slices.Clone(saved), slices.Clone(candidates), slices.Clone(requests)
			last := &rows[len(rows)-1]
			switch name {
			case "duplicate":
				rows = append(rows, *last)
			case "duplicate request":
				rs = append(rs, rs[0])
			case "id":
				last.ID = "wrong"
			case "user":
				last.UserID = "another"
			case "pool":
				last.PoolID = "another"
			case "node":
				last.NodeID = "another"
			case "public IP":
				last.PublicIP = "8.8.4.4"
			case "group":
				last.GroupID = "another"
			case "squad":
				last.SquadID = "another"
			case "product":
				last.Product = "another"
			case "scope":
				last.Scope = ScopeDedicated
			case "priority":
				last.Priority++
			case "foreign candidate":
				last.CandidateID = "unknown"
			case "capacity":
				cs[0].Capacity = 1
			case "unconfirmed":
				cs[0].Confirmed = false
			case "conflict":
				cs[0].State = AddressConflict
			case "denied":
				rs[0].ACL.DeniedProducts = boolSet("base")
			case "missing request":
				rs = rs[1:]
			case "ambiguous key":
				last.UserID += "\x00"
			}
			if got, err := RestoreAllocator(cs, rows, rs); err == nil || got != nil {
				t.Fatal("invalid checkpoint exposed an allocator")
			}
			if !slices.Equal(saved, a.Assignments()) {
				t.Fatal("restore changed the running allocator")
			}
		})
	}
}

func TestIP03RecoveryRechecksGrantsAndRejectsStalePlans(t *testing.T) {
	a, cs, rs := seededSharedPool(t, 8)
	saved := a.Assignments()
	c := cs[0]
	if err := a.SetSharedHealth(c.ID, c.PublicIP, false); err != nil {
		t.Fatal(err)
	}
	plan, err := a.PreviewSharedRecovery(c.ID, rs)
	if err != nil {
		t.Fatal(err)
	}
	target := plan.Moves()[1].Before.UserID
	i := slices.IndexFunc(rs, func(r Request) bool { return r.UserID == target })
	for _, name := range []string{"denied", "missing", "foreign squad", "different pool", "different product", "changed ACL", "duplicate"} {
		t.Run(name, func(t *testing.T) {
			fresh := slices.Clone(rs)
			switch name {
			case "denied":
				fresh[i].ACL.DeniedProducts = boolSet("base")
			case "missing":
				fresh = slices.Delete(fresh, i, i+1)
			case "foreign squad":
				fresh[i].SquadID = "another"
			case "different pool":
				fresh[i].PoolID = "another"
			case "different product":
				fresh[i].Product = "another"
			case "changed ACL":
				fresh[i].ACL.BaseProducts = boolSet("base", "extra")
			case "duplicate":
				fresh = append(fresh, fresh[i])
			}
			if err := a.ApplySharedRecovery(plan, fresh); err == nil || !slices.Equal(a.Assignments(), saved) {
				t.Fatal("stale approval changed assignments")
			}
			for _, c := range cs {
				if a.Load(c.ID) != 2 {
					t.Fatal("partial recovery")
				}
			}
		})
	}
	other, err := RestoreAllocator(cs, saved, rs)
	if err != nil {
		t.Fatal(err)
	}
	if err := other.SetSharedHealth(c.ID, c.PublicIP, false); err != nil {
		t.Fatal(err)
	}
	if err := other.ApplySharedRecovery(plan, rs); !errors.Is(err, ErrConflict) {
		t.Fatal("approval crossed restart")
	}
	if err := a.SetSharedHealth(c.ID, c.PublicIP, true); err != nil {
		t.Fatal(err)
	}
	if err := a.SetSharedHealth(c.ID, c.PublicIP, false); err != nil {
		t.Fatal(err)
	}
	if err := a.ApplySharedRecovery(plan, rs); !errors.Is(err, ErrConflict) {
		t.Fatal("approval survived health ABA")
	}
	plan, err = a.PreviewSharedRecovery(c.ID, rs)
	if err != nil {
		t.Fatal(err)
	}
	if !a.Release(rs[i]) {
		t.Fatal("release")
	}
	if err := a.ApplySharedRecovery(plan, rs); !errors.Is(err, ErrConflict) {
		t.Fatal("approval survived release")
	}
}

func TestIP03RecoveryKeepsSquadPoolAndPrivateOwnership(t *testing.T) {
	const pool = "pool"
	source, target, foreign, open, other := testCandidate("a", pool, ScopeShared), testCandidate("b", pool, ScopeShared), testCandidate("00", pool, ScopeShared), testCandidate("c", pool, ScopeShared), testCandidate("01", "elsewhere", ScopeShared)
	source.GroupID, target.GroupID, foreign.GroupID = "team", "team", "different"
	private, dedicated, group := testCandidate("private", pool, ScopePersonal), testCandidate("single", pool, ScopeDedicated), testCandidate("group", pool, ScopeGroup)
	private.OwnerID, dedicated.OwnerID, group.GroupID = "p", "d", "team"
	candidates := []Candidate{foreign, source, target, open, other, private, dedicated, group}
	a, err := NewAllocator(candidates)
	if err != nil {
		t.Fatal(err)
	}
	r := testSharedRequest("owner", pool, "base")
	r.SquadID = "team"
	p := Request{UserID: "p", PoolID: pool, Product: "paid", ACL: ACL{PersonalProducts: boolSet("paid"), PersonalIDs: boolSet(private.ID)}}
	d := Request{UserID: "d", PoolID: pool, Product: "paid", ACL: ACL{PersonalProducts: boolSet("paid"), DedicatedNodeIDs: boolSet(dedicated.NodeID)}}
	g := Request{UserID: "g", SquadID: "team", PoolID: pool, Product: "group", ACL: ACL{GroupProducts: boolSet("group"), GroupResourceIDs: boolSet(group.ID)}}
	rs := []Request{r, p, d, g}
	for _, req := range rs {
		if _, err := a.Assign(req); err != nil {
			t.Fatal(err)
		}
	}
	if a.Load(source.ID) != 1 || a.Load(foreign.ID) != 0 {
		t.Fatal("initial selection crossed the group boundary")
	}
	saved := a.Assignments()
	cs := slices.Clone(candidates)
	cs[5].Healthy = false
	if got, err := RestoreAllocator(cs, saved, rs); err == nil || got != nil {
		t.Fatal("restored unhealthy personal candidate")
	}
	cs[5] = private
	cs[6].OwnerID = "other"
	if got, err := RestoreAllocator(cs, saved, rs); err == nil || got != nil {
		t.Fatal("restored reassigned dedicated node")
	}
	a, err = RestoreAllocator(candidates, saved, rs)
	if err != nil {
		t.Fatal(err)
	}
	public, err := a.Assign(testSharedRequest("outside", pool, "base"))
	if err != nil || public.CandidateID != open.ID {
		t.Fatal("foreign team admitted after restart or open resource hidden")
	}
	for _, c := range []Candidate{private, dedicated, group} {
		if err := a.SetSharedHealth(c.ID, c.PublicIP, false); !errors.Is(err, ErrNoAccess) {
			t.Fatal("altered non-shared address")
		}
	}
	for _, c := range []Candidate{source, target} {
		if err := a.SetSharedHealth(c.ID, c.PublicIP, false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = a.PreviewSharedRecovery(source.ID, rs); !errors.Is(err, ErrCapacity) {
		t.Fatal("fallback to foreign, open or private address")
	}
	if err := a.SetSharedHealth(target.ID, target.PublicIP, true); err != nil {
		t.Fatal(err)
	}
	plan, err := a.PreviewSharedRecovery(source.ID, rs)
	if err != nil || len(plan.Moves()) != 1 || plan.Moves()[0].After.CandidateID != target.ID {
		t.Fatal("wrong restricted target")
	}
	before := a.Assignments()
	if err := a.ApplySharedRecovery(plan, rs); err != nil {
		t.Fatal(err)
	}
	after := a.Assignments()
	for i, row := range before {
		if row.CandidateID != source.ID && row != after[i] {
			t.Fatal("unrelated slot changed")
		}
	}
}

func TestIP03RecoveryOneSlotShortLeavesAllAssignments(t *testing.T) {
	a, cs, rs := seededSharedPool(t, 301)
	source := cs[0]
	if err := a.SetSharedHealth(source.ID, source.PublicIP, false); err != nil {
		t.Fatal(err)
	}
	saved := a.Assignments()
	plan, err := a.PreviewSharedRecovery(source.ID, rs)
	if !errors.Is(err, ErrCapacity) || len(plan.Moves()) != 0 || !slices.Equal(saved, a.Assignments()) {
		t.Fatal("partial preview with only 300 healthy slots")
	}
	var freed Request
	for _, row := range saved {
		if row.CandidateID != source.ID {
			freed = Request{UserID: row.UserID, PoolID: row.PoolID}
			break
		}
	}
	if !a.Release(freed) {
		t.Fatal("could not free last required slot")
	}
	plan, err = a.PreviewSharedRecovery(source.ID, rs)
	if err != nil || len(plan.Moves()) != 76 {
		t.Fatal("new preview after capacity became available")
	}
	if err := a.ApplySharedRecovery(plan, rs); err != nil {
		t.Fatal(err)
	}
	for _, c := range cs[1:] {
		if a.Load(c.ID) != 100 {
			t.Fatal("incorrect final occupancy")
		}
	}
}

func TestIP03RecoveryRespectsRevisedWeightsWithoutRebalancing(t *testing.T) {
	a, cs, rs := seededSharedPool(t, 40)
	saved := a.Assignments()
	cs[0].Healthy = false
	cs[1].Weight = 2
	restored, err := RestoreAllocator(cs, saved, rs)
	if err != nil || !slices.Equal(saved, restored.Assignments()) {
		t.Fatal("weight change moved existing customers")
	}
	plan, err := restored.PreviewSharedRecovery(cs[0].ID, rs)
	if err != nil || len(plan.Moves()) != 10 {
		t.Fatal("recovery preview")
	}
	for _, m := range plan.Moves() {
		if m.After.CandidateID != cs[1].ID {
			t.Fatal("weighted load ignored")
		}
	}
	if err := restored.ApplySharedRecovery(plan, rs); err != nil {
		t.Fatal(err)
	}
	if restored.Load(cs[1].ID) != 20 || restored.Load(cs[2].ID) != 10 || restored.Load(cs[3].ID) != 10 {
		t.Fatal("weighted recovery changed healthy slots")
	}
}

func TestIP03RestoreIsolatesMissingOrUnverifiedSharedIP(t *testing.T) {
	original, previous, requests := seededSharedPool(t, 300)
	saved := original.Assignments()
	source := previous[0]
	for _, name := range []string{"missing", "unverified", "confirmation lost", "missing observation"} {
		t.Run(name, func(t *testing.T) {
			current := slices.Clone(previous)
			switch name {
			case "missing":
				current = current[1:]
			case "unverified":
				current[0].State = AddressUnverified
			case "confirmation lost":
				current[0].Confirmed = false
			case "missing observation":
				current[0].Confirmed = false
				current[0].State = AddressUnverified
				current[0].PublicIP = ""
			}
			if got, err := RestoreAllocator(current, saved, requests); err == nil || got != nil {
				t.Fatal("strict restore accepted unavailable inventory")
			}
			a, err := RestoreAllocatorAfterLoss(previous, current, saved, requests, nil)
			if err != nil || !slices.Equal(a.Assignments(), saved) {
				t.Fatalf("isolated recovery: %v", err)
			}
			if err := a.SetSharedHealth(source.ID, source.PublicIP, true); !errors.Is(err, ErrUnconfirmed) {
				t.Fatal("health alone reactivated unconfirmed address")
			}
			for _, row := range saved {
				probe := testSharedRequest(row.UserID, row.PoolID, row.Product)
				probe.SquadID = row.SquadID
				got, err := a.Assign(probe)
				if row.CandidateID == source.ID {
					if !errors.Is(err, ErrUnavailable) {
						t.Fatal("isolated assignment admitted")
					}
				} else if err != nil || got != row {
					t.Fatal("healthy assignment moved or blocked")
				}
			}
			probe := testSharedRequest("new", "pool", "base")
			got, err := a.Assign(probe)
			if err != nil || got.CandidateID == source.ID || !a.Release(probe) {
				t.Fatal("new client received isolated address")
			}
			reconfirmed, err := RestoreAllocatorAfterLoss(previous, previous, a.Assignments(), requests, nil)
			if err != nil || !slices.Equal(reconfirmed.Assignments(), saved) {
				t.Fatal("fresh confirmation lost reservations")
			}
			plan, err := a.PreviewSharedRecovery(source.ID, requests)
			if err != nil || len(plan.Moves()) != 75 || a.Load(source.ID) != 75 {
				t.Fatal("wrong recovery scope")
			}
			if err := a.ApplySharedRecovery(plan, requests); err != nil {
				t.Fatal(err)
			}
			after := a.Assignments()
			for i, row := range saved {
				if row.CandidateID != source.ID && row != after[i] {
					t.Fatal("healthy assignment changed")
				}
			}
			if a.Load(source.ID) != 0 || len(after) != 300 {
				t.Fatal("wrong final occupancy")
			}
		})
	}
}

func TestIP03RestoreRejectsSubstitutedOrReusedInventory(t *testing.T) {
	a, cs, requests := seededSharedPool(t, 8)
	for _, name := range []string{"unknown previous", "unverified previous", "wrong node", "wrong scope", "different group", "new IP", "reused IP", "conflict", "excluded", "forged slot", "missing private", "dedicated overlap"} {
		t.Run(name, func(t *testing.T) {
			previous, current, saved := slices.Clone(cs), slices.Clone(cs), a.Assignments()
			switch name {
			case "unknown previous":
				previous = previous[1:]
			case "unverified previous":
				previous[0].Confirmed = false
			case "wrong node":
				current[0].NodeID = "changed"
			case "wrong scope":
				current[0].Scope = ScopeGroup
			case "different group":
				current[0].GroupID = "different"
			case "new IP":
				current[0].PublicIP = "8.8.8.8"
			case "reused IP":
				current[0].ID = "replacement"
			case "conflict":
				current[0].State = AddressConflict
			case "excluded":
				current[0].State = AddressExcluded
			case "forged slot":
				saved[0].PublicIP = "8.8.4.4"
				current = current[1:]
			case "missing private":
				previous[0].Scope = ScopePersonal
				current = current[1:]
			case "dedicated overlap":
				current[0] = testCandidate("other", "pool", ScopeDedicated)
				current[0].NodeID = cs[0].NodeID
			}
			if got, err := RestoreAllocatorAfterLoss(previous, current, saved, requests, nil); err == nil || got != nil {
				t.Fatal("unverified catalog substitution")
			}
		})
	}
}

func TestIP03ExplicitRevocationThenFreshRecovery(t *testing.T) {
	original, cs, requests := seededSharedPool(t, 300)
	source := cs[0]
	saved := original.Assignments()
	current := cs[1:]
	live, err := RestoreAllocatorAfterLoss(cs, current, saved, requests, nil)
	if err != nil {
		t.Fatal(err)
	}
	before, err := live.PreviewSharedRecovery(source.ID, requests)
	if err != nil {
		t.Fatal(err)
	}
	revoked := before.Moves()[0].Before
	fresh := slices.Clone(requests)
	i := slices.IndexFunc(fresh, func(r Request) bool { return r.UserID == revoked.UserID })
	fresh[i].ACL.DeniedProducts = boolSet(revoked.Product)
	if _, err := live.PreviewSharedRecovery(source.ID, fresh); !errors.Is(err, ErrNoAccess) {
		t.Fatal("deny silently skipped")
	}
	if err := live.RevokeSharedAssignments([]Assignment{revoked}, fresh); err != nil {
		t.Fatal(err)
	}
	if err := live.ApplySharedRecovery(before, requests); !errors.Is(err, ErrConflict) {
		t.Fatal("approval survived revocation")
	}
	if err := live.RevokeSharedAssignments([]Assignment{revoked}, fresh); !errors.Is(err, ErrConflict) {
		t.Fatal("replayed revocation")
	}
	restarted, err := RestoreAllocatorAfterLoss(cs, current, saved, fresh, []Assignment{revoked})
	if err != nil || !slices.Equal(live.Assignments(), restarted.Assignments()) {
		t.Fatal("restart lost surviving assignments")
	}
	for _, a := range []*Allocator{live, restarted} {
		plan, err := a.PreviewSharedRecovery(source.ID, fresh)
		if err != nil || len(plan.Moves()) != 74 || a.Load(source.ID) != 74 {
			t.Fatal("expected exactly 74 surviving clients")
		}
		if err := a.ApplySharedRecovery(plan, fresh); err != nil {
			t.Fatal(err)
		}
		if len(a.Assignments()) != 299 || a.Load(source.ID) != 0 {
			t.Fatal("revoked assignment restored")
		}
		if _, err := a.Assign(fresh[i]); !errors.Is(err, ErrNoAccess) {
			t.Fatal("denied user served")
		}
	}
}

func TestIP03RevocationRejectsUnknownAndStaleRights(t *testing.T) {
	a, cs, rs := seededSharedPool(t, 8)
	saved := a.Assignments()
	for _, name := range []string{"missing", "missing ACL", "still allowed", "unlisted deny", "stale squad", "forged slot", "duplicate", "one unconfirmed"} {
		t.Run(name, func(t *testing.T) {
			fresh, revoked := slices.Clone(rs), slices.Clone(saved[:1])
			i := slices.IndexFunc(fresh, func(r Request) bool { return r.UserID == revoked[0].UserID })
			fresh[i].ACL.DeniedProducts = boolSet("base")
			switch name {
			case "missing":
				fresh = slices.Delete(fresh, i, i+1)
			case "missing ACL":
				fresh[i].ACL = ACL{}
			case "still allowed":
				fresh[i] = rs[i]
			case "unlisted deny":
				revoked = nil
			case "stale squad":
				revoked[0].SquadID = "stale"
			case "forged slot":
				revoked[0].NodeID = "changed"
			case "duplicate":
				revoked = append(revoked, revoked[0])
			case "one unconfirmed":
				revoked = append(revoked, saved[1])
			}
			if len(revoked) > 0 && a.RevokeSharedAssignments(revoked, fresh) == nil {
				t.Fatal("stale revocation accepted")
			}
			if !slices.Equal(a.Assignments(), saved) {
				t.Fatal("partial release")
			}
			if got, err := RestoreAllocatorAfterLoss(cs, cs, saved, fresh, revoked); err == nil || got != nil {
				t.Fatal("stale restart revocation accepted")
			}
		})
	}
}

func TestIP03SquadChangeMovesSharedOnlyAfterSuccess(t *testing.T) {
	t.Run("leave squad for unrestricted shared address", func(t *testing.T) {
		old, open := testCandidate("a", "pool", ScopeShared), testCandidate("b", "pool", ScopeShared)
		old.GroupID = "old"
		open.Capacity = 1
		a, err := NewAllocator([]Candidate{old, open})
		if err != nil {
			t.Fatal(err)
		}
		r := testSharedRequest("leaver", "pool", "base")
		r.SquadID = "old"
		start, err := a.Assign(r)
		if err != nil || start.CandidateID != old.ID {
			t.Fatal("missing initial group slot")
		}
		r.SquadID = ""
		busy := testSharedRequest("busy", "pool", "base")
		if _, err := a.Assign(busy); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Assign(r); !errors.Is(err, ErrCapacity) || a.Load(old.ID) != 1 || a.Load(open.ID) != 1 {
			t.Fatal("full address changed original slot")
		}
		if !a.Release(busy) {
			t.Fatal("failed to release destination")
		}
		moved, err := a.Assign(r)
		if err != nil || moved.SquadID != "" || moved.ID != start.ID || moved.CandidateID != open.ID || a.Load(old.ID) != 0 || a.Load(open.ID) != 1 {
			t.Fatal("leaver did not move atomically")
		}
	})
	for _, squad := range []string{"", "new"} {
		t.Run("explicit deny after squad change to "+squad, func(t *testing.T) {
			old, open := testCandidate("a", "pool", ScopeShared), testCandidate("b", "pool", ScopeShared)
			old.GroupID = "old"
			candidates := []Candidate{old, open}
			a, err := NewAllocator(candidates)
			if err != nil {
				t.Fatal(err)
			}
			r := testSharedRequest("leaver", "pool", "base")
			r.SquadID = "old"
			before, err := a.Assign(r)
			if err != nil || before.CandidateID != old.ID {
				t.Fatal("missing original assignment")
			}
			other := testSharedRequest("neighbor", "pool", "base")
			stable, err := a.Assign(other)
			if err != nil {
				t.Fatal(err)
			}
			saved := a.Assignments()
			r.SquadID = squad
			r.ACL.DeniedProducts = boolSet("base")
			fresh := []Request{r, other}
			revoked := []Assignment{before}
			if _, err := a.Assign(r); !errors.Is(err, ErrNoAccess) || !slices.Equal(saved, a.Assignments()) {
				t.Fatal("denied request moved or released an assignment")
			}
			if got, err := RestoreAllocatorAfterLoss(candidates, candidates, saved, fresh, nil); err == nil || got != nil {
				t.Fatal("implicit revocation accepted")
			}
			if err := a.RevokeSharedAssignments(revoked, fresh); err != nil {
				t.Fatal(err)
			}
			restarted, err := RestoreAllocatorAfterLoss(candidates, candidates[1:], saved, fresh, revoked)
			if err != nil {
				t.Fatal(err)
			}
			for _, cur := range []*Allocator{a, restarted} {
				if !slices.Equal(cur.Assignments(), []Assignment{stable}) || cur.Load(old.ID) != 0 || cur.Load(open.ID) != 1 {
					t.Fatal("wrong assignment removed")
				}
			}
		})
	}
	from, to := testCandidate("a", "pool", ScopeShared), testCandidate("b", "pool", ScopeShared)
	from.GroupID, to.GroupID, to.Capacity = "old", "new", 1
	r := testSharedRequest("user", "pool", "base")
	r.SquadID = "old"
	a, err := NewAllocator([]Candidate{from, to})
	if err != nil {
		t.Fatal(err)
	}
	before, err := a.Assign(r)
	if err != nil {
		t.Fatal(err)
	}
	r.SquadID = "new"
	filler := r
	filler.UserID = "filler"
	if _, err := a.Assign(filler); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Assign(r); !errors.Is(err, ErrCapacity) || a.Load(from.ID) != 1 || a.Load(to.ID) != 1 {
		t.Fatal("failed move lost capacity")
	}
	if !a.Release(filler) {
		t.Fatal("release target")
	}
	denied := r
	denied.ACL.DeniedProducts = boolSet(r.Product)
	if _, err := a.Assign(denied); !errors.Is(err, ErrNoAccess) || a.Assignments()[0] != before {
		t.Fatal("denied move changed assignment")
	}
	got, err := a.Assign(r)
	if err != nil || got.ID != before.ID || got.SquadID != "new" || got.CandidateID != to.ID || a.Load(from.ID) != 0 || a.Load(to.ID) != 1 {
		t.Fatal("shared move not atomic")
	}
	for _, scope := range []Scope{ScopeGroup, ScopePersonal, ScopeDedicated} {
		paid := testCandidate("paid", "pool", scope)
		paid.GroupID, paid.OwnerID = "old", "user"
		a, err := NewAllocator([]Candidate{paid, to})
		if err != nil {
			t.Fatal(err)
		}
		old := r
		old.SquadID = "old"
		old.ACL = ACL{PersonalProducts: boolSet("base"), PersonalIDs: boolSet(paid.ID), DedicatedNodeIDs: boolSet(paid.NodeID), GroupProducts: boolSet("base"), GroupResourceIDs: boolSet(paid.ID)}
		if _, err := a.Assign(old); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Assign(r); !errors.Is(err, ErrNoAccess) || a.Load(paid.ID) != 1 || a.Load(to.ID) != 0 {
			t.Fatal("non-shared assignment fell back to shared")
		}
	}
}

func TestIP03RecoveryConcurrentApprovalAndLastSlot(t *testing.T) {
	source, target := testCandidate("a", "pool", ScopeShared), testCandidate("b", "pool", ScopeShared)
	source.Capacity, target.Capacity = 1, 1
	for i := 0; i < 30; i++ {
		a, err := NewAllocator([]Candidate{source, target})
		if err != nil {
			t.Fatal(err)
		}
		r := testSharedRequest("owner", "pool", "base")
		if _, err := a.Assign(r); err != nil {
			t.Fatal(err)
		}
		if err := a.SetSharedHealth(source.ID, source.PublicIP, false); err != nil {
			t.Fatal(err)
		}
		rs := []Request{r}
		plan, err := a.PreviewSharedRecovery(source.ID, rs)
		if err != nil {
			t.Fatal(err)
		}
		begin := make(chan struct{})
		results := make(chan error, 3)
		for range 2 {
			go func() { <-begin; results <- a.ApplySharedRecovery(plan, rs) }()
		}
		go func() { <-begin; _, err := a.Assign(testSharedRequest("buyer", "pool", "base")); results <- err }()
		close(begin)
		winners := 0
		for range 3 {
			err := <-results
			if err == nil {
				winners++
			} else if !errors.Is(err, ErrConflict) && !errors.Is(err, ErrCapacity) {
				t.Fatal(err)
			}
		}
		if winners != 1 || a.Load(target.ID) != 1 || a.Load(source.ID)+a.Load(target.ID) != len(a.Assignments()) {
			t.Fatal("last slot not atomic")
		}
	}
}
