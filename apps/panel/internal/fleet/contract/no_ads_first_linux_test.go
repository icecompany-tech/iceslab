//go:build linux

package contract

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// Refuse to count a closed-to-closed update as the first migration.
// Read the actual push and operator change exported by the PG fixture.
func requireOpenPlainRoute(t *testing.T, raw json.RawMessage, restricted wire.EntryDrawing, a, b string) {
	t.Helper()
	type rule struct {
		VlessRoute, OutboundTag string
		User                    json.RawMessage
	}
	var initial struct{ RoutingRules []rule }
	var next []rule
	if a == "" || b == "" || a == b || json.Unmarshal(raw, &initial) != nil || json.Unmarshal(restricted.RoutingRules, &next) != nil || len(next) == 0 {
		t.Fatal("invalid first ACL evidence")
	}
	const first = "cascade-link-out-chain-d1"
	open, closed := 0, 0
	for _, r := range initial.RoutingRules {
		if !slices.Contains(strings.Split(r.VlessRoute, ","), "1") {
			continue
		}
		if r.OutboundTag != first || r.User != nil {
			t.Fatal("initial direction already scoped")
		}
		open++
	}
	for i, r := range next {
		if !slices.Contains(strings.Split(r.VlessRoute, ","), "1") {
			continue
		}
		if i == len(next)-1 && r.OutboundTag == "blocked" && r.User == nil {
			continue
		}
		var users []string
		if r.OutboundTag != first || json.Unmarshal(r.User, &users) != nil || !slices.Equal(users, []string{b}) {
			t.Fatal("first ACL does not isolate the revoked user")
		}
		closed++
	}
	last := next[len(next)-1]
	if open != 1 || closed != 1 || last.OutboundTag != "blocked" || !slices.Contains(strings.Split(last.VlessRoute, ","), "1") {
		t.Fatal("missing open door or terminal trap")
	}
}

func checkFirstPlainClosure(t *testing.T, udp *profileDatagrams, probe func(string, string, string), hold func(string, string) *heldProfile, restrict, replay, restore func()) {
	t.Helper()
	first := hold("A0001", "2-p0")
	other := hold("B0001", "1-p0")
	kept := hold("A0002", "2-p0")
	u1 := udp.openAssociation(t, "A0001", "19441")
	u2 := udp.openAssociation(t, "A0002", "19442")
	ub := udp.openAssociation(t, "B0001", "19441")
	first.check(t, false)
	other.check(t, false)
	kept.check(t, false)
	restrict()
	// The open direction has no per-user stream owner. A real process
	// replacement cuts even the allowed streams. Prove fresh access too.
	first.check(t, true)
	other.check(t, true)
	kept.check(t, true)
	u1.check(t, true)
	u2.check(t, true)
	ub.check(t, true)
	check := func() {
		probe("B0001", "google.test", "1-p0")
		probe("A0002", "google.test", "2-p0")
		probe("A0001", "google.test", "")
		udp.probe(t, "A0002", 19443, false, "19442")
		udp.probe(t, "A0001", 19443, false, "")
		udp.probe(t, "B0001", 19443, false, "19441")
	}
	check()
	b := hold("B0001", "1-p0")
	k := hold("A0002", "2-p0")
	bu := udp.openAssociation(t, "B0001", "19441")
	ku := udp.openAssociation(t, "A0002", "19442")
	verifyHeld := func() {
		b.check(t, false)
		k.check(t, false)
		bu.check(t, false)
		ku.check(t, false)
	}
	if replay != nil {
		replay()
		verifyHeld()
		check()
	}
	// This name changes exits on restoration. The literal on the
	// same VLESS tag must not be closed together with it.
	named := udp.openDestination(t, "A0002", "19442", uuid.NewString()+".control.test")
	restore()
	verifyHeld()
	named.check(t, true)
	udp.openDestination(t, "A0002", "19441", uuid.NewString()+".control.test")
	probe("A0001", "google.test", "2-p0")
	udp.probe(t, "A0001", 19443, false, "19441")
	want := 16
	if replay != nil {
		want += 2
	}
	if udp.closed != 4 || udp.retained != want {
		t.Fatal("incomplete first closure checks")
	}
	if replay == nil {
		fmt.Println("FIRST_RIVER_CHECKED tcp=3 udp=3 reconnect=2 restored=live domain=moved")
		return
	}
	fmt.Println("FIRST_PLAIN_CHECKED tcp=3 udp=3 reconnect=2 replay=denied restored=live domain=moved")
}
