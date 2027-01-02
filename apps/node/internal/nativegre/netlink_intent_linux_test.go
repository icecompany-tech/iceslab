package nativegre

import (
	"context"
	"errors"
	"testing"
	"time"
)

type interruptedInstall struct {
	rpdbDriver
	installed int
}

func (d *interruptedInstall) change(ctx context.Context, obj rpdbObject, add bool) error {
	if err := d.rpdbDriver.change(ctx, obj, add); err != nil {
		return err
	}
	d.installed++
	if add && d.installed == 2 {
		panic(errRPDBFixture)
	}
	return nil
}

// Interrupt the real executor between a simulated kernel change and its
// ACK. Reopen the file journal and discard the original route writer.
func TestLinuxNetlinkInterruptedInstall(t *testing.T) {
	ctx := t.Context()
	f := testFixture()
	links, devices, owner, _ := newGRELinkFixture(t)
	routes, rules, _ := rpdbFixtureAt(t, EntrySide, links.id.StoreID)
	devices.first.index, devices.last.index = 92, 92
	path := &pathFixture{observed: f.entry}
	fence := &fakeKernel{observed: f.entry, now: &f.now}
	dir := initializeTestJournal(t, links.id)
	start := func(r *LinuxRPDB) (*Executor, *fileJournal) {
		backend, err := newFixtureNetlink(links, r, path)
		if err != nil {
			t.Fatal(err)
		}
		j, err := lockFileJournal(dir, links.id)
		if err != nil {
			t.Fatal(err)
		}
		e, err := NewExecutor(links.local, backend, fence, j)
		if err != nil {
			t.Fatal(err)
		}
		e.now = func() time.Time { return f.now }
		e.after = func(time.Duration, func()) {}
		return e, j
	}
	open := routes.open
	routes.open = func(ctx context.Context, ns uint64) (rpdbDriver, error) {
		driver, err := open(ctx, ns)
		return &interruptedInstall{rpdbDriver: driver}, err
	}
	e, j := start(routes)
	func() {
		defer j.release()
		defer func() {
			if recover() != errRPDBFixture {
				t.Fatal("expected interruption before second route ACK")
			}
		}()
		_, _ = e.preparePlan(ctx, f.plan, f.pair, f.exit.Claims)
	}()
	if len(rules.objects) != 2 || devices.current == nil || fence.allows() || rules.held || path.held {
		t.Fatal("incorrect interruption point")
	}
	deny := func(context.Context, Endpoint, JournalIdentity, NetlinkPlan, int, string) (func(), error) {
		t.Fatal("intent treated as a completed ACK")
		return nil, ErrNativeGREConflict
	}
	noProof, err := NewRecoverableLinuxRPDB(links.local, links.id, routes.authority, deny)
	if err != nil {
		t.Fatal(err)
	}
	noProof.open = open
	noProof.authority = func(_ context.Context, local Endpoint, id JournalIdentity, p NetlinkPlan, index int, action RPDBAction) (func(), error) {
		if !path.held || rules.held || local != links.local || id != links.id || p.Owner != owner || index != 0 || action != RPDBCheckAbsent {
			t.Fatal("unexpected pre-ACK absence check")
		}
		rules.held = true
		return func() { rules.held = false }, nil
	}
	next, fresh := start(noProof)
	rec := loadTestRecord(t, fresh, owner.Slot)
	if rec.Phase != Preparing || rec.RouteIntent == "" || rec.RouteACK != "" {
		t.Fatal("partial install lost its intent or minted an ACK")
	}
	if next.Recover(ctx, owner.Slot) == nil || len(rules.writes) != 2 || devices.current == nil {
		t.Fatal("removed routes without intent authority")
	}
	fresh.release()
	checked := 0
	prove := func(_ context.Context, local Endpoint, id JournalIdentity, p NetlinkPlan, idx int, raw string) (func(), error) {
		if rules.held || !path.held || local != links.local || id != links.id || idx != 92 || raw != rec.RouteIntent || p.Owner != owner || fence.allows() {
			return nil, ErrNativeGREConflict
		}
		checked++
		rules.held = true
		return func() { rules.held = false }, nil
	}
	restart := func() (*Executor, *fileJournal) {
		b, err := NewIntentRecoverableLinuxRPDB(links.local, links.id, routes.authority, deny, prove)
		if err != nil {
			t.Fatal(err)
		}
		b.open = open
		return start(b)
	}
	rules.failAt, rules.loseACK = 3, true
	retry, j2 := restart()
	if err = retry.Recover(ctx, owner.Slot); !errors.Is(err, errRPDBFixture) || len(rules.objects) != 1 || devices.current == nil {
		t.Fatalf("expected interrupted cleanup: %v", err)
	}
	after := loadTestRecord(t, j2, owner.Slot)
	if after.Phase != Closing || after.RouteIntent != rec.RouteIntent || after.RouteACK != "" {
		t.Fatal("interrupted cleanup lost intent")
	}
	j2.release()
	finish, j3 := restart()
	defer j3.release()
	if err = finish.Recover(ctx, owner.Slot); err != nil {
		t.Fatal(err)
	}
	after = loadTestRecord(t, j3, owner.Slot)
	if after.Phase != Closed || after.RouteIntent != "" || after.RouteACK != "" || after.Projection != "" || len(rules.objects) != 0 || len(rules.writes) != 4 || devices.current != nil || checked != 2 || fence.allows() {
		t.Fatal("cleanup incomplete or repeated a deletion")
	}
}

func TestLinuxNetlinkIntentStoreFailure(t *testing.T) {
	links, devices, _, _ := newGRELinkFixture(t)
	routes, rules, plan := rpdbFixtureAt(t, EntrySide, links.id.StoreID)
	devices.first.index, devices.last.index = 92, 92
	path := &pathFixture{observed: testFixture().entry}
	backend, err := newFixtureNetlink(links, routes, path)
	if err != nil {
		t.Fatal(err)
	}
	err = backend.PrepareWithIntent(t.Context(), plan, path.observed.Token, func(_ context.Context, raw string) error {
		if !path.held || !rules.held || rules.readCalls == 0 || len(rules.writes) != 0 || validateRouteReceipt(plan, raw) != nil {
			t.Fatal("intent outside the empty-scope window")
		}
		return ErrJournalCapacity
	})
	if !errors.Is(err, ErrJournalCapacity) || len(rules.writes) != 0 || len(routes.owned) != 0 || rules.held || path.held {
		t.Fatal("route mutation before durable intent")
	}
}

func TestLinuxNetlinkLostAddACKWithoutRestart(t *testing.T) {
	ctx := t.Context()
	links, devices, owner, _ := newGRELinkFixture(t)
	routes, rules, plan := rpdbFixtureAt(t, EntrySide, links.id.StoreID)
	devices.first.index, devices.last.index = 92, 92
	path := &pathFixture{observed: testFixture().entry}
	allowed := false
	raw := ""
	intent := func(_ context.Context, _ Endpoint, _ JournalIdentity, p NetlinkPlan, idx int, persisted string) (func(), error) {
		if !allowed || !path.held || rules.held || idx != 92 || p.Owner != owner || raw == "" || persisted != raw {
			return nil, ErrNativeGREUnready
		}
		rules.held = true
		return func() { rules.held = false }, nil
	}
	ack := func(context.Context, Endpoint, JournalIdentity, NetlinkPlan, int, string) (func(), error) {
		t.Fatal("ACK authority cannot stand in for continuous intent ownership")
		return nil, ErrNativeGREConflict
	}
	b, err := NewIntentRecoverableLinuxRPDB(links.local, links.id, routes.authority, ack, intent)
	if err != nil {
		t.Fatal(err)
	}
	b.open = routes.open
	backend, err := newFixtureNetlink(links, b, path)
	if err != nil {
		t.Fatal(err)
	}
	rules.failAt, rules.loseACK = 2, true
	err = backend.PrepareWithIntent(ctx, plan, path.observed.Token, func(_ context.Context, s string) error { raw = s; return nil })
	if !errors.Is(err, errRPDBFixture) || len(rules.objects) != 2 || raw == "" {
		t.Fatal("did not simulate lost installation ACK")
	}
	if _, err = b.RouteReceipt(plan); err == nil {
		t.Fatal("ambiguous installation minted ACK")
	}
	if err = backend.RemoveWithIntent(ctx, plan, raw); !errors.Is(err, ErrNativeGREUnready) || len(rules.writes) != 2 {
		t.Fatal("unproved cleanup")
	}
	allowed = true
	next := b.owned[owner.Slot].projection[2]
	rules.objects[next] = struct{}{}
	if err = backend.RemoveWithIntent(ctx, plan, raw); err == nil || len(rules.writes) != 2 {
		t.Fatal("deleted an object beyond the attempted prefix")
	}
	delete(rules.objects, next)
	rules.failAt = 3
	if err = backend.RemoveWithIntent(ctx, plan, raw); !errors.Is(err, errRPDBFixture) || len(rules.objects) != 1 || len(b.owned) != 1 || devices.current == nil {
		t.Fatal("partial deletion lost reservation")
	}
	if err = backend.RemoveWithIntent(ctx, plan, raw); err != nil || len(rules.writes) != 4 || len(rules.objects) != 0 || len(b.owned) != 0 || devices.current != nil || rules.held || path.held {
		t.Fatalf("ambiguous installation cleanup: %v", err)
	}
}

func TestLinuxNetlinkRecoveryDenialOnlyAllowsAbsenceCheck(t *testing.T) {
	ctx := t.Context()
	old, kernel, plan, raw := preparedRPDBRouteReceipt(t)
	writes := len(kernel.writes)
	readCount, denials := 0, 0
	permitted := true
	absence := func(_ context.Context, _ Endpoint, _ JournalIdentity, p NetlinkPlan, i int, action RPDBAction) (func(), error) {
		if action != RPDBCheckAbsent || i != 0 || kernel.held || p.Owner != plan.Owner {
			t.Fatal("unsafe recovery action")
		}
		readCount++
		if !permitted {
			return nil, ErrNativeGREConflict
		}
		kernel.held = true
		return func() { kernel.held = false }, nil
	}
	deny := func(context.Context, Endpoint, JournalIdentity, NetlinkPlan, int, string) (func(), error) {
		denials++
		return nil, ErrNativeGREUnready
	}
	local := old.local
	local.Generation = testID(67)
	current, err := NewIntentRecoverableLinuxRPDB(local, old.id, absence, deny, deny)
	if err != nil {
		t.Fatal(err)
	}
	current.open = old.open
	occupied := kernel.objects
	for _, remove := range []func(context.Context, NetlinkPlan, string) error{current.RemoveWithIntent, current.RemoveWithReceipt} {
		kernel.objects = occupied
		permitted = true
		if err = remove(ctx, plan, raw); !errors.Is(err, ErrNativeGREUnready) || !errors.Is(err, ErrNativeGREConflict) {
			t.Fatalf("accepted nonempty scope: %v", err)
		}
		kernel.objects = make(map[rpdbObject]struct{})
		permitted = false
		if err = remove(ctx, plan, raw); !errors.Is(err, ErrNativeGREConflict) {
			t.Fatalf("accepted missing read lease: %v", err)
		}
		permitted = true
		if err = remove(ctx, plan, raw); err != nil {
			t.Fatal(err)
		}
	}
	if readCount != 6 || denials != 6 || len(kernel.writes) != writes || kernel.held || len(current.owned) != 0 {
		t.Fatal("absence check mutated the recovered scope")
	}
}
