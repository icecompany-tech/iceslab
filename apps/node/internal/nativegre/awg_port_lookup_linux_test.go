package nativegre

import (
	"encoding/json"
	"testing"
	"time"
)

func TestAWGPortLookupResponse(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	f := newAWGPortPrepareFixture(t, awgPortFixtureOptions{phase: Active, at: now})
	plan := portInstallFixture(now)
	h := newTestControl(t, &plan, ExitSide)
	grant := AWGPortGrant{Reservation: f.reservation, Installation: testID(84), Fence: h.fence}
	q := portGrantCommand(grant)
	req := portLookupRequest{q.Node, q.Generation, q.Reservation, q.Version, q.Nonce}
	valid := portLookupResponse{q, grant.Fence.ValidUntil, grant.Reservation.LeaseUntil}
	raw, _ := json.Marshal(valid)
	got, e := decodePortLookup(raw, req, now)
	if e != nil || !got.MatchesInstall(q) || got != grant {
		t.Fatal("fresh exact authority rejected")
	}
	reject := func(raw []byte) {
		t.Helper()
		if v, err := decodePortLookup(raw, req, now); err == nil || v != (AWGPortGrant{}) {
			t.Fatal("foreign or stale authority accepted")
		}
	}
	reject(append(raw, ' '))
	reject(append(raw[:len(raw)-1], []byte(`,"unknown":0}`)...))
	for _, edit := range []func(*portLookupResponse){
		func(x *portLookupResponse) { x.Command.Nonce = testID(88) },
		func(x *portLookupResponse) { x.Command.Node = testID(88) },
		func(x *portLookupResponse) { x.Command.Generation = testID(88) },
		func(x *portLookupResponse) { x.Command.Reservation = testID(88) },
		func(x *portLookupResponse) { x.Command.Version++ },
		func(x *portLookupResponse) { x.Command.First++ },
		func(x *portLookupResponse) { x.Command.Scope = "" },
		func(x *portLookupResponse) { x.RouteUntil = x.RouteUntil.Add(time.Second) },
		func(x *portLookupResponse) { x.LeaseUntil = x.RouteUntil.Add(-time.Nanosecond) },
	} {
		x := valid
		edit(&x)
		b, _ := json.Marshal(x)
		reject(b)
	}
	raw, _ = json.Marshal(valid)
	if _, err := decodePortLookup(raw, req, valid.RouteUntil); err == nil {
		t.Fatal("expired grant accepted")
	}
}
