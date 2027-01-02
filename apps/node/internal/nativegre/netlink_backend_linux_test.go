package nativegre

import (
	"context"
	"errors"
	"testing"
	"time"
)

type pathFixture struct {
	observed Observation
	held     bool
	denied   bool
}

func (p *pathFixture) ObservePath(context.Context, Endpoint, JournalIdentity, Owner, NativeGREPlan) (Observation, error) {
	return p.observed, nil
}
func (p *pathFixture) AcquireProjection(_ context.Context, _ Endpoint, _ JournalIdentity, plan NetlinkPlan, action ProjectionAction, token string) (func(), error) {
	if p.held || p.denied || action == ProjectionPrepare && token != p.observed.Token {
		return nil, ErrNativeGREConflict
	}
	p.held = true
	plan.Rules[0].Priority++ // must not change the stored or applied drawing
	return func() { p.held = false }, nil
}

func TestLinuxNetlinkProjectionLifecycle(t *testing.T) {
	ctx := t.Context()
	f := testFixture()
	links, devices, owner, _ := newGRELinkFixture(t)
	foreign, _, _ := rpdbFixture(t, EntrySide)
	path := &pathFixture{observed: f.entry}
	if b, err := newFixtureNetlink(links, foreign, path); b != nil || err == nil {
		t.Fatal("combined two installations")
	}
	routes, rules, plan := rpdbFixtureAt(t, EntrySide, links.id.StoreID)
	devices.first.index, devices.last.index = 92, 92
	oldOpen := routes.open
	routes.open = func(ctx context.Context, ns uint64) (rpdbDriver, error) {
		if !path.held {
			t.Fatal("route access without lease")
		}
		return oldOpen(ctx, ns)
	}
	oldLink := links.open
	links.open = func(ctx context.Context, ns uint64) (greLinkMutation, error) {
		if !path.held {
			t.Fatal("link access without lease")
		}
		return oldLink(ctx, ns)
	}
	backend, err := newFixtureNetlink(links, routes, path)
	if err != nil {
		t.Fatal(err)
	}
	obs, err := backend.Observe(ctx, owner, f.plan)
	if err != nil || obs.Token == "" {
		t.Fatal("observation unavailable")
	}
	drift := owner
	drift.Digest[0] ^= 1
	if _, err := backend.Observe(ctx, drift, f.plan); err == nil {
		t.Fatal("wrong owner accepted")
	}
	if err := backend.PrepareOwned(ctx, plan, "stale"); err == nil || len(devices.writes) != 0 || len(rules.writes) != 0 {
		t.Fatal("stale observation mutated state")
	}
	if err := backend.PrepareOwned(ctx, plan, obs.Token); err != nil {
		t.Fatal(err)
	}
	if err := backend.CheckOwned(ctx, plan); err != nil || path.held || len(rules.objects) == 0 || devices.current == nil {
		t.Fatalf("incomplete install: %v", err)
	}
	if err := backend.RemoveOwned(ctx, owner); err == nil {
		t.Fatal("owner-only deletion")
	}
	path.denied = true
	if err := backend.RemoveProjection(ctx, plan); err == nil || devices.current == nil || len(rules.objects) == 0 {
		t.Fatal("mutation without cleanup authority")
	}
	path.denied = false
	rules.failAt = len(rules.writes) + 1
	if err := backend.RemoveProjection(ctx, plan); !errors.Is(err, errRPDBFixture) || devices.current == nil || path.held {
		t.Fatalf("device removed before rule ACK: %v", err)
	}
	rules.failAt = 0
	if err := backend.RemoveProjection(ctx, plan); err != nil || path.held || devices.current != nil || len(rules.objects) != 0 {
		t.Fatalf("cleanup failed: %v", err)
	}
	if err := backend.CheckOwned(ctx, plan); err == nil {
		t.Fatal("stale verification")
	}
}

// The file journal is real. Adapters receive synthetic netlink ACKs and
// observe the very same objects after reopening the journal without the original routing writer.
func TestLinuxNetlinkJournalLifecycle(t *testing.T) {
	ctx := t.Context()
	f := testFixture()
	links, devices, owner, _ := newGRELinkFixture(t)
	routes, rules, _ := rpdbFixtureAt(t, EntrySide, links.id.StoreID)
	devices.first.index, devices.last.index = 92, 92
	path := &pathFixture{observed: f.entry}
	backend, err := newFixtureNetlink(links, routes, path)
	if err != nil {
		t.Fatal(err)
	}
	dir := initializeTestJournal(t, links.id)
	j, err := lockFileJournal(dir, links.id)
	if err != nil {
		t.Fatal(err)
	}
	fence := &fakeKernel{observed: f.entry, now: &f.now}
	e, err := NewExecutor(links.local, backend, fence, j)
	if err != nil {
		t.Fatal(err)
	}
	e.now = func() time.Time { return f.now }
	e.after = func(time.Duration, func()) {}
	if got, err := e.preparePlan(ctx, f.plan, f.pair, f.exit.Claims); err != nil || got != owner {
		t.Fatalf("prepare: %v", err)
	}
	rec := loadTestRecord(t, j, owner.Slot)
	plan, err := rec.decodeProjection()
	if err != nil || rec.RouteACK == "" || rec.RouteACK != rec.RouteIntent || validateRouteReceipt(plan, rec.RouteACK) != nil {
		t.Fatal("no durable route receipt")
	}
	if got, err := e.preparePlan(ctx, f.plan, f.pair, f.exit.Claims); err != nil || got != owner {
		t.Fatalf("exact replay: %v", err)
	}
	if got := loadTestRecord(t, j, owner.Slot); got != rec {
		t.Fatal("replay changed persisted proof")
	}
	j.release()
	fresh, err := lockFileJournal(dir, links.id)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.release()
	restarted, _, _ := rpdbFixtureAt(t, EntrySide, links.id.StoreID)
	restarted.authority = func(ctx context.Context, local Endpoint, id JournalIdentity, p NetlinkPlan, idx int, action RPDBAction) (func(), error) {
		if idx != 0 || action != RPDBCheckAbsent || local != links.local || id != links.id || !path.held {
			return nil, ErrNativeGREConflict
		}
		rules.held = true
		return func() { rules.held = false }, nil
	}
	restarted.open = routes.open
	restartedBackend, err := newFixtureNetlink(links, restarted, path)
	if err != nil {
		t.Fatal(err)
	}
	next, err := NewExecutor(links.local, restartedBackend, fence, fresh)
	if err != nil {
		t.Fatal(err)
	}
	writes := len(rules.writes)
	err = next.Recover(ctx, owner.Slot)
	after := loadTestRecord(t, fresh, owner.Slot)
	if err == nil || after.Phase != Closing || after.Projection != rec.Projection || after.RouteACK != rec.RouteACK || len(rules.writes) != writes || devices.current == nil {
		t.Fatal("unproved continuity allowed deletion or lost the original plan")
	}
	// A separate authority must confirm uninterrupted control of this
	// exact namespace since the ACK, including across the process change.
	proven := false
	restarted, err = NewRecoverableLinuxRPDB(links.local, links.id, routes.authority,
		func(_ context.Context, local Endpoint, id JournalIdentity, p NetlinkPlan, idx int, receipt string) (func(), error) {
			if !path.held || local != links.local || id != links.id || idx != 92 || receipt != rec.RouteACK || p.Owner != owner || fence.allows() || rules.held {
				return nil, ErrNativeGREConflict
			}
			proven = true
			rules.held = true
			return func() { rules.held = false }, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	restarted.open = routes.open
	confirmed, err := newFixtureNetlink(links, restarted, path)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := NewExecutor(links.local, confirmed, fence, fresh)
	if err != nil {
		t.Fatal(err)
	}
	if err = retry.Recover(ctx, owner.Slot); err != nil {
		t.Fatal(err)
	}
	after = loadTestRecord(t, fresh, owner.Slot)
	if !proven || len(restarted.owned) != 0 || after.Phase != Closed || after.RouteACK != "" || after.RouteIntent != "" || after.Projection != "" || devices.current != nil || len(rules.objects) != 0 {
		t.Fatal("incomplete cleanup")
	}
}

// The test devices only exist in memory, so isolate the kernel reads too.
func newFixtureNetlink(links *LinuxGRELink, routes *LinuxRPDB, path LinuxPathAuthority) (*LinuxNetlink, error) {
	b, err := NewLinuxNetlink(links, routes, path)
	if err == nil {
		b.checkPath = func(context.Context, NetlinkPlan, int) error { return nil }
	}
	return b, err
}
