package pathhealth_test

import (
	"net/netip"
	"testing"
	"time"

	health "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/pathhealth"
)

func path() health.Path {
	return health.Path{Layer: "path", Entry: "in", Transport: "test", Exit: "out", Service: "fixture", Version: "v1", PublicIP: netip.MustParseAddr("192.0.2.1")}
}

func monitor(t *testing.T, ttl time.Duration) health.Monitor {
	t.Helper()
	m, err := health.New(path(), []health.Point{{ID: "a", ASN: 1}, {ID: "b", ASN: 2}, {ID: "c", ASN: 1}}, ttl)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func at(minutes int) time.Time {
	return time.Unix(1700000000, 0).UTC().Add(time.Duration(minutes) * time.Minute)
}

func sample(n int, point, status string) health.Measurement {
	return health.Measurement{Path: path(), Point: point, Sequence: uint64(n), At: at(n), Outcome: status, ControlOK: true}
}

func round(t *testing.T, m health.Monitor, n int, results ...health.Measurement) health.Monitor {
	t.Helper()
	next, err := m.Observe(at(n), uint64(n), results)
	if err != nil {
		t.Fatal(err)
	}
	return next
}

func both(t *testing.T, m health.Monitor, n int, status string) health.Monitor {
	return round(t, m, n, sample(n, "a", status), sample(n, "b", status))
}

func TestConsecutiveRoundsAndCooldown(t *testing.T) {
	m := monitor(t, time.Hour)
	for i := 1; i <= 3; i++ {
		m = both(t, m, i, "fail")
		d := m.DecisionFor(at(i), 0)
		if d.Streak != i || d.BlockNew != (i == 3) {
			t.Fatalf("round %d: %+v", i, d)
		}
	}
	for i := 4; i <= 12; i++ {
		m = both(t, m, i, "pass")
	}
	d := m.DecisionFor(at(12), 0)
	if !d.BlockNew || d.Reason != "cooldown" || !d.CooldownUntil.Equal(at(13)) {
		t.Fatalf("cooldown: %+v", d)
	}
	m = both(t, m, 13, "pass")
	if d = m.DecisionFor(at(13), 0); d.BlockNew || d.Status != "healthy" || !d.CooldownUntil.Equal(at(23)) {
		t.Fatalf("recovery: %+v", d)
	}
}

func TestLocalFailureAndIndependentPoints(t *testing.T) {
	m := monitor(t, time.Hour)
	for i := 1; i <= 3; i++ {
		m = round(t, m, i, sample(i, "a", "fail"), sample(i, "c", "fail"))
	}
	if d := m.DecisionFor(at(3), 0); d.BlockNew || d.Reason != "insufficient_networks" {
		t.Fatalf("one network became global: %+v", d)
	}
	if !m.DecisionFor(at(3), 1).BlockNew || m.DecisionFor(at(3), 2).BlockNew {
		t.Fatal("incorrect scope")
	}
	m = round(t, m, 4, sample(4, "a", "fail"), sample(4, "b", "pass"))
	if d := m.DecisionFor(at(4), 0); d.Status != "degraded" || d.BlockNew {
		t.Fatalf("disagreement: %+v", d)
	}
}

func TestReplayAndForeignMeasurementAreAtomic(t *testing.T) {
	m := both(t, monitor(t, time.Hour), 1, "fail")
	v := sample(2, "b", "fail")
	for _, mutate := range []func(*health.Measurement){
		func(v *health.Measurement) { v.Point = "a" },
		func(v *health.Measurement) { v.Point = "foreign" },
		func(v *health.Measurement) { v.Sequence = 1 },
		func(v *health.Measurement) { v.At = at(1) },
		func(v *health.Measurement) { v.At = at(3) },
		func(v *health.Measurement) { v.Path.Version = "v2" },
		func(v *health.Measurement) { v.Path.Service = "another" },
		func(v *health.Measurement) { v.Path.PublicIP = netip.MustParseAddr("192.0.2.2") },
		func(v *health.Measurement) { v.Outcome = "invalid" },
	} {
		bad := v
		mutate(&bad)
		next, err := m.Observe(at(2), 2, []health.Measurement{sample(2, "a", "fail"), bad})
		if err == nil || next.DecisionFor(at(2), 0).Streak != 1 {
			t.Fatal("partial commit or invalid observation accepted")
		}
	}
	if _, err := m.Observe(at(2), 1, nil); err == nil {
		t.Fatal("replayed round accepted")
	}
	next := both(t, m, 2, "fail")
	if next.DecisionFor(at(2), 0).Streak != 2 || m.DecisionFor(at(2), 1).Streak != 1 {
		t.Fatal("previous value mutated")
	}
}

func TestUnknownAndExpiredResultsAreNotVotes(t *testing.T) {
	for _, bad := range []string{"timeout", "unknown", "control", "stale", "degraded", "gap"} {
		t.Run(bad, func(t *testing.T) {
			m := monitor(t, 4*time.Minute)
			m = both(t, both(t, m, 1, "fail"), 2, "fail")
			v := sample(3, "b", "fail")
			switch bad {
			case "control":
				v.ControlOK = false
			case "stale":
				m = round(t, m, 3, sample(3, "a", "fail"), sample(3, "b", "unknown"))
				m = round(t, m, 4, sample(4, "a", "fail"), sample(4, "b", "fail"))
				if d := m.DecisionFor(at(8), 0); d.Status != "stale" || d.Streak != 0 {
					t.Fatal(d)
				}
				m = both(t, m, 9, "fail")
				if m.DecisionFor(at(9), 0).Streak != 1 {
					t.Fatal("expired streak")
				}
				return
			case "gap":
				m = both(t, m, 4, "fail")
				if m.DecisionFor(at(4), 0).Streak != 1 {
					t.Fatal("skipped round counted")
				}
				return
			default:
				v.Outcome = bad
			}
			m = round(t, m, 3, sample(3, "a", "fail"), v)
			if d := m.DecisionFor(at(3), 0); d.BlockNew || d.Streak != 0 {
				t.Fatalf("%s: %+v", bad, d)
			}
			m = both(t, m, 4, "fail")
			if m.DecisionFor(at(4), 0).Streak != 1 {
				t.Fatal("streak not reset")
			}
		})
	}
}

func TestOverloadRequiresExplicitRecovery(t *testing.T) {
	m := monitor(t, 5*time.Minute)
	if _, err := m.Control(at(1), "overload", "  "); err == nil {
		t.Fatal("missing reason")
	}
	m, err := m.Control(at(1), "overload", "capacity exhausted")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Control(at(2), "auto", "unverified"); err == nil {
		t.Fatal("resumed without confirmation")
	}
	for i := 2; i <= 5; i++ {
		m = both(t, m, i, "pass")
	}
	for _, asn := range []uint32{0, 1, 2, 3} {
		d := m.DecisionFor(at(5), asn)
		if !d.BlockNew || d.Reason != "manual_recovery_required" || d.OperatorReason != "capacity exhausted" {
			t.Fatal(d)
		}
	}
	if _, err = m.Control(at(5), "freeze", "bypass"); err == nil {
		t.Fatal("freeze bypassed overload")
	}
	if _, err = m.Control(at(10), "auto", "stale"); err == nil {
		t.Fatal("expired evidence authorized resume")
	}
	m, err = m.Control(at(6), "auto", "capacity verified")
	if err != nil || m.DecisionFor(at(6), 0).BlockNew {
		t.Fatal("manual resume failed")
	}
}

func TestManualFreeze(t *testing.T) {
	m, err := monitor(t, time.Hour).Control(at(1), "freeze", "maintenance")
	if err != nil {
		t.Fatal(err)
	}
	for i := 2; i <= 5; i++ {
		m = both(t, m, i, "fail")
	}
	if d := m.DecisionFor(at(5), 0); d.BlockNew || d.Reason != "operator_freeze" || d.Status != "unavailable" {
		t.Fatal(d)
	}
	m, err = m.Control(at(6), "auto", "maintenance done")
	if err != nil {
		t.Fatal(err)
	}
	m = both(t, m, 7, "fail")
	if m.DecisionFor(at(7), 0).Streak != 1 {
		t.Fatal("pre-freeze votes reused")
	}
}

func TestDelayedVotesAndRecoveryAfterCooldown(t *testing.T) {
	m := monitor(t, 5*time.Minute)
	m = both(t, m, 5, "fail")
	m = round(t, m, 6, sample(2, "c", "fail"), sample(6, "b", "fail"))
	m = both(t, m, 7, "fail")
	if d := m.DecisionFor(at(7), 0); d.Streak != 1 || d.BlockNew {
		t.Fatalf("expired middle vote: %+v", d)
	}
	m = both(t, both(t, m, 8, "fail"), 9, "fail")
	if !m.DecisionFor(at(19), 0).BlockNew {
		t.Fatal("expired measurement reversed withdrawal")
	}
	for i := 20; i <= 22; i++ {
		m = both(t, m, i, "pass")
		if d := m.DecisionFor(at(i), 0); d.BlockNew != (i < 22) {
			t.Fatalf("return on pass %d: %+v", i-19, d)
		}
	}
}

func TestPointReasonAndStaleControl(t *testing.T) {
	m := monitor(t, time.Minute)
	v := sample(1, "a", "pass")
	v.ControlOK = false
	m = round(t, m, 1, v)
	if d := m.DecisionFor(at(1), 1); d.Status != "unknown" || d.Reason != "control_unavailable" || d.BlockNew {
		t.Fatal(d)
	}
	if d := m.DecisionFor(at(2), 1); d.Status != "stale" || d.BlockNew {
		t.Fatal(d)
	}
	m = round(t, m, 3, sample(2, "a", "fail"), sample(2, "b", "fail"))
	if d := m.DecisionFor(at(3), 0); d.Status != "stale" || d.Streak != 0 {
		t.Fatal(d)
	}
}
