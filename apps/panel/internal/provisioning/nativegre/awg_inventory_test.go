package nativegre

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestAWGRouteInventoryAfterRecovery(t *testing.T) {
	f := newFixture(t)
	if _, err := f.c.Apply(t.Context(), f.plan); err != nil {
		t.Fatal(err)
	}
	r := f.s.record
	fresh := func(side Side, closed bool) wire.NativeGREInventory {
		end := f.plan.Entry
		if side == Exit {
			end = f.plan.Exit
		}
		s := wire.NativeGREInventory{Schema: 1, NodeID: end.NodeID, Generation: end.Generation, Revision: "9", ObservedAt: f.now, NativeGREv1: true, Resources: emptyTestResources(end.NodeID)}
		if closed {
			s.Retained = []wire.NativeGREManagedClaim{retainedTestClaim(r, side)}
		} else {
			s.Managed = []wire.NativeGREManagedClaim{r.liveTestClaim(side)}
		}
		if s.Validate(end.NodeID, f.now) != nil {
			t.Fatal("invalid inventory fixture")
		}
		return s
	}
	check := func(label string, entry, exit wire.NativeGREInventory, wantClosed, unknown bool) {
		t.Helper()
		reads := 0
		agent := inventoryAgent{testTransport: f.transport, read: func(node uuid.UUID) (wire.NativeGREInventory, error) {
			reads++
			if reads > 2 || (reads == 1 && node != r.Plan.Entry.NodeID) || (reads == 2 && node != r.Plan.Exit.NodeID) {
				t.Fatal("inventory order")
			}
			s := entry
			if reads == 2 {
				s = exit
			}
			if s.Revision == "" {
				return s, context.DeadlineExceeded
			}
			return s, nil
		}}
		closed, err := awgRouteClosed(t.Context(), agent, r, func() time.Time { return f.now })
		if closed != wantClosed || (err != nil) != unknown || (unknown && !errors.Is(err, wire.ErrNativeGREUnready)) || reads != 2 {
			t.Fatalf("%s: closed=%v err=%v reads=%d", label, closed, err, reads)
		}
	}
	a, b := fresh(Entry, false), fresh(Exit, false)
	check("active", a, b, false, false)
	check("entry closed", fresh(Entry, true), b, true, false)
	check("exit closed", a, fresh(Exit, true), true, false)
	s := fresh(Entry, true)
	s.Generation = uuid.New()
	s.NativeGREv1 = false
	missing := wire.NativeGREInventory{}
	check("new generation retains old deny", s, missing, true, false)
	check("entry timeout, exit closed", missing, fresh(Exit, true), true, false)
	check("entry timeout", missing, b, false, true)
	check("exit timeout", a, missing, false, true)
	check("both unreachable", missing, missing, false, true)
	for _, bad := range []string{"attempt", "digest", "revision", "link", "source", "stale", "pre-probe", "node", "missing", "duplicate", "old generation", "partial", "wrong deadline"} {
		s := fresh(Entry, true)
		c := &s.Retained[0]
		switch bad {
		case "attempt":
			c.AttemptID = uuid.New()
		case "digest":
			c.PlanSHA256 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		case "revision":
			c.Revision = "2"
		case "link":
			c.LinkID = uuid.New()
		case "source":
			c.Resources.Routes = []netip.Prefix{netip.MustParsePrefix("10.99.0.4/32")}
		case "stale":
			s.ObservedAt = f.now.Add(-wire.NativeGREInventoryMaxAge)
		case "pre-probe":
			s.ObservedAt = f.now.Add(-time.Nanosecond)
		case "node":
			s.NodeID = uuid.New()
		case "missing":
			s.Retained = nil
		case "duplicate":
			s.Managed = a.Managed
		case "old generation":
			s = fresh(Entry, false)
			s.Generation = uuid.New()
		case "partial":
			s = fresh(Entry, false)
			s.Managed[0].ActiveUntil = nil
		case "wrong deadline":
			s = fresh(Entry, false)
			cutoff := s.Managed[0].ActiveUntil.Add(-time.Second)
			s.Managed[0].ActiveUntil = &cutoff
		}
		check(bad, s, b, false, true)
	}
}
