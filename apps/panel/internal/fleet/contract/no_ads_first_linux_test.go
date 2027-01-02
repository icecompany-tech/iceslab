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
	mode := "plain"
	if replay == nil {
		mode = "river"
	}
	var first, other, kept *heldProfile
	var u1, u2, ub *heldAssociation
	t28ClosureStep(t, mode, "open", 1, func() { first = hold("A0001", "2-p0") })
	t28ClosureStep(t, mode, "open", 2, func() { other = hold("B0001", "1-p0") })
	t28ClosureStep(t, mode, "open", 3, func() { kept = hold("A0002", "2-p0") })
	t28ClosureStep(t, mode, "open", 4, func() { u1 = udp.openAssociation(t, "A0001", "19441") })
	t28ClosureStep(t, mode, "open", 5, func() { u2 = udp.openAssociation(t, "A0002", "19442") })
	t28ClosureStep(t, mode, "open", 6, func() { ub = udp.openAssociation(t, "B0001", "19441") })
	t28ClosureStep(t, mode, "open", 7, func() { first.check(t, false) })
	t28ClosureStep(t, mode, "open", 8, func() { other.check(t, false) })
	t28ClosureStep(t, mode, "open", 9, func() { kept.check(t, false) })
	t28ClosureStep(t, mode, "restrict", 1, restrict)
	// The open direction has no per-user stream owner. A real process
	// replacement cuts even the allowed streams. Prove fresh access too.
	t28ClosureStep(t, mode, "restrict", 2, func() { first.check(t, true) })
	t28ClosureStep(t, mode, "restrict", 3, func() { other.check(t, true) })
	t28ClosureStep(t, mode, "restrict", 4, func() { kept.check(t, true) })
	t28ClosureStep(t, mode, "restrict", 5, func() { u1.check(t, true) })
	t28ClosureStep(t, mode, "restrict", 6, func() { u2.check(t, true) })
	t28ClosureStep(t, mode, "restrict", 7, func() { ub.check(t, true) })
	check := func(phase string, base int) {
		t28ClosureStep(t, mode, phase, base, func() { probe("B0001", "google.test", "1-p0") })
		t28ClosureStep(t, mode, phase, base+1, func() { probe("A0002", "google.test", "2-p0") })
		t28ClosureStep(t, mode, phase, base+2, func() { probe("A0001", "google.test", "") })
		t28ClosureStep(t, mode, phase, base+3, func() { udp.probe(t, "A0002", 19443, false, "19442") })
		t28ClosureStep(t, mode, phase, base+4, func() { udp.probe(t, "A0001", 19443, false, "") })
		t28ClosureStep(t, mode, phase, base+5, func() { udp.probe(t, "B0001", 19443, false, "19441") })
	}
	check("restrict", 8)
	var b, k *heldProfile
	var bu, ku *heldAssociation
	t28ClosureStep(t, mode, "reconnect", 1, func() { b = hold("B0001", "1-p0") })
	t28ClosureStep(t, mode, "reconnect", 2, func() { k = hold("A0002", "2-p0") })
	t28ClosureStep(t, mode, "reconnect", 3, func() { bu = udp.openAssociation(t, "B0001", "19441") })
	t28ClosureStep(t, mode, "reconnect", 4, func() { ku = udp.openAssociation(t, "A0002", "19442") })
	verifyHeld := func(phase string, base int) {
		t28ClosureStep(t, mode, phase, base, func() { b.check(t, false) })
		t28ClosureStep(t, mode, phase, base+1, func() { k.check(t, false) })
		t28ClosureStep(t, mode, phase, base+2, func() { bu.check(t, false) })
		t28ClosureStep(t, mode, phase, base+3, func() { ku.check(t, false) })
	}
	if replay != nil {
		t28ClosureStep(t, mode, "replay", 1, replay)
		verifyHeld("replay", 2)
		check("replay", 6)
	}
	// This name changes exits on restoration. The literal on the
	// same VLESS tag must not be closed together with it.
	var named *heldAssociation
	t28ClosureStep(t, mode, "restore", 1, func() {
		named = udp.openDestination(t, "A0002", "19442", uuid.NewString()+".control.test")
	})
	t28ClosureStep(t, mode, "restore", 2, restore)
	verifyHeld("restore", 3)
	t28ClosureStep(t, mode, "restore", 7, func() { named.check(t, true) })
	t28ClosureStep(t, mode, "restore", 8, func() {
		udp.openDestination(t, "A0002", "19441", uuid.NewString()+".control.test")
	})
	t28ClosureStep(t, mode, "restore", 9, func() { probe("A0001", "google.test", "2-p0") })
	t28ClosureStep(t, mode, "restore", 10, func() { udp.probe(t, "A0001", 19443, false, "19441") })
	want := 16
	if replay != nil {
		want += 2
	}
	t28ClosureStep(t, mode, "verify", 1, func() {
		if udp.closed != 4 || udp.retained != want {
			t.Fatal("incomplete first closure checks")
		}
	})
	if replay == nil {
		fmt.Println("FIRST_RIVER_CHECKED tcp=3 udp=3 reconnect=2 restored=live domain=moved")
		return
	}
	fmt.Println("FIRST_PLAIN_CHECKED tcp=3 udp=3 reconnect=2 replay=denied restored=live domain=moved")
}

func t28ClosureStep(t *testing.T, mode, phase string, step int, action func()) {
	t.Helper()
	wasFailed := t.Failed()
	defer func() {
		if !wasFailed && t.Failed() {
			fmt.Printf("T28_CLOSURE mode=%s phase=%s step=%d\n", mode, phase, step)
		}
	}()
	action()
}
