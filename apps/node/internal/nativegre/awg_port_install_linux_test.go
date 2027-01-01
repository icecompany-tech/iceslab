package nativegre

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/awgports"
)

// Exercise the actual controller validation, drawing compiler and durable
// journal. The fixture supplies synthetic Linux observations. Its namespace
// differs from the process, so a real socket claim must never succeed here.
func TestAWGPortInstallAuthority(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	f := newAWGPortPrepareFixture(t, awgPortFixtureOptions{phase: Active, at: now})
	plan := portInstallFixture(now)
	h := newTestControl(t, &plan, ExitSide)
	ctrl, e := NewControl(f.runtime.Executor, h.control.inspect, h.kernel)
	if e != nil {
		t.Fatal(e)
	}
	b := ctrl.executor.netlink.(*LinuxNetlink)
	b.path = &pathFixture{observed: plan.exit}
	r := f.reservation
	grant := AWGPortGrant{Reservation: r, Installation: testID(84), Fence: h.fence}
	q := portGrantCommand(grant)
	current := grant
	calls := 0
	lookup := func(ctx context.Context, key awgports.ReservationRef) (AWGPortGrant, error) {
		calls++
		if key != r.Ref {
			t.Fatal("request supplied authority outside the reservation")
		}
		return current, ctx.Err()
	}
	if _, e := f.runtime.PortInstaller(h.control, lookup); e == nil {
		t.Fatal("other executor accepted")
	}
	if _, e := f.runtime.PortInstaller(ctrl, nil); e == nil {
		t.Fatal("missing reservation authority")
	}
	install, e := f.runtime.PortInstaller(ctrl, lookup)
	if e != nil || install == nil {
		t.Fatal("current exit refused")
	}
	resolve := ctrl.portAuthority(q, lookup)
	check := func(ok bool) {
		t.Helper()
		before := calls
		got, d, err := resolve(t.Context(), r.Ref)
		if calls != before+1 || ok != (err == nil) || ok && (got != r || !reflect.DeepEqual(d, f.drawing)) || !ok && (got != (awgports.Reservation{}) || !reflect.DeepEqual(d, Drawing{})) {
			t.Fatalf("invalid grant lookup %d success=%t error=%v", calls, ok, err)
		}
	}
	check(true)
	for name, change := range map[string]func(*AWGPortGrant){
		"installation":  func(a *AWGPortGrant) { a.Installation = testID(93) },
		"id":            func(a *AWGPortGrant) { a.Reservation.Ref.ID = testID(96) },
		"version":       func(a *AWGPortGrant) { a.Reservation.Ref.Version++ },
		"lease":         func(a *AWGPortGrant) { a.Reservation.LeaseID = testID(90) },
		"lease-version": func(a *AWGPortGrant) { a.Reservation.LeaseVersion++ },
		"short-lease":   func(a *AWGPortGrant) { a.Reservation.LeaseUntil = a.Fence.ValidUntil.Add(-time.Nanosecond) },
		"device":        func(a *AWGPortGrant) { a.Reservation.DeviceID = testID(91) },
		"local":         func(a *AWGPortGrant) { a.Reservation.LocalIP = r.LocalIP.Next() },
		"peer":          func(a *AWGPortGrant) { a.Reservation.PeerIP = r.PeerIP.Next() },
		"transport":     func(a *AWGPortGrant) { a.Reservation.Transport = "tcp" },
		"range":         func(a *AWGPortGrant) { a.Reservation.Last++ },
		"shift":         func(a *AWGPortGrant) { a.Reservation.PeerFirst++ },
		"generation":    func(a *AWGPortGrant) { a.Fence.Generation = testID(94) },
		"entry":         func(a *AWGPortGrant) { a.Fence.Side = NativeGREEntry },
		"revision":      func(a *AWGPortGrant) { a.Fence.Revision = "2" },
		"attempt":       func(a *AWGPortGrant) { a.Fence.AttemptID = testID(95) },
		"link":          func(a *AWGPortGrant) { a.Fence.LinkID = testID(97) },
		"plan":          func(a *AWGPortGrant) { a.Fence.PlanSHA256 = fmt.Sprintf("%064x", 1) },
		"same-second":   func(a *AWGPortGrant) { a.Fence.ValidUntil = a.Fence.ValidUntil.Add(time.Nanosecond) },
	} {
		t.Run(name, func(t *testing.T) {
			current = grant
			change(&current)
			got, d, e := resolve(t.Context(), r.Ref)
			if e == nil || got != (awgports.Reservation{}) || !reflect.DeepEqual(d, Drawing{}) {
				t.Fatal("foreign grant returned a drawing")
			}
		})
	}
	current = grant
	plan.pair.Approved = false
	check(false)
	plan.pair.Approved = true
	b.path = &pathFixture{observed: plan.entry}
	check(false)
	b.path = &pathFixture{observed: plan.exit}
	check(true)
	// A self-consistent command with a recomputed scope must still agree
	// with the independently held installation and reservation.
	wrong := q
	wrong.PeerFirst++
	wrong.Scope = fmt.Sprintf("%x", wrong.Mapping())
	if !wrong.Valid(false) {
		t.Fatal("invalid negative fixture")
	}
	before := len(f.kernel.authority)
	if claim, e := install(t.Context(), wrong); e == nil || claim != nil || len(f.kernel.authority) != before {
		t.Fatal("unapproved mapping reached route inspection")
	}
	if claim, e := install(t.Context(), q); e == nil || claim != nil || len(f.kernel.authority) != before+1 || f.kernel.authority[before] != RPDBCheck {
		t.Fatal("expected route check followed by namespace refusal")
	}
	// Local readback must run the route check independently of the issuer.
	// The fake namespace is rejected only after the RPDB check.
	owner := f.drawing.Fence.Owner
	o := awgports.ExitObservation{Reservation: r, NodeID: owner.NodeID, Generation: owner.Generation, LinkID: owner.LinkID, AttemptID: owner.AttemptID,
		RouteRevision: owner.Revision, PlanDigest: owner.Digest, RouteUntil: f.drawing.Fence.ValidUntil}
	priorCalls := calls
	before = len(f.kernel.authority)
	if _, err := f.runtime.recheckPortExit(t.Context(), ctrl, o); err == nil || calls != priorCalls || len(f.kernel.authority) != before+1 || f.kernel.authority[before] != RPDBCheck {
		t.Fatal("local readback skipped route check or used issuer")
	}
	changed := o
	changed.PlanDigest[0] ^= 1
	if _, err := f.runtime.recheckPortExit(t.Context(), ctrl, changed); err == nil || calls != priorCalls || len(f.kernel.authority) != before+1 {
		t.Fatal("foreign plan reached local route")
	}
	f.changeTable(func(table *nftFakeTable) { table.lease = false })
	if _, err := f.runtime.recheckPortExit(t.Context(), ctrl, o); err == nil || calls != priorCalls || len(f.kernel.authority) != before+1 {
		t.Fatal("local readback ignored stale fence")
	}
	if claim, e := install(t.Context(), q); e == nil || claim != nil || len(f.kernel.authority) != before+1 {
		t.Fatal("stale exit grant accepted")
	}
}
