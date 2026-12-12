package app

import (
	"fmt"
	"testing"
	"time"
)

func TestScheduledResetAndRetentionCalendar(t *testing.T) {
	tests := []struct{ name, after, want string }{
		{"reset-traffic-daily", "2028-02-28T00:05:00Z", "2028-02-29T00:05:00Z"},
		{"reset-traffic-monthly-rolling", "2028-02-28T23:59:59Z", "2028-02-29T00:10:00Z"},
		{"reset-traffic-weekly", "2026-12-07T00:15:00Z", "2026-12-14T00:15:00Z"},
		{"reset-traffic-monthly", "2026-12-01T00:20:00Z", "2027-01-01T00:20:00Z"},
		{"prune-node-minute-traffic", "2026-12-31T23:05:00Z", "2027-01-01T00:05:00Z"},
		{"prune-history", "2026-12-31T03:29:59Z", "2026-12-31T03:30:00Z"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			at, e := time.Parse(time.RFC3339, tc.after)
			if e != nil {
				t.Fatal(e)
			}
			want, e := time.Parse(time.RFC3339, tc.want)
			if e != nil {
				t.Fatal(e)
			}
			for _, s := range standSchedules() {
				if s.name == tc.name {
					if got := s.next(at.In(time.FixedZone("test", 3*3600))); !got.Equal(want) || !s.next(want.Add(-time.Nanosecond)).Equal(want) {
						t.Fatalf("unexpected UTC slot %v", got)
					}
					return
				}
			}
			t.Fatal("schedule missing")
		})
	}
}

func TestStandSchedulerRegistersAllPlannedJobs(t *testing.T) {
	want := map[string]bool{
		"node-healthcheck-poll":         true,
		"node-stats-poll":               true,
		"review-find-expired":           true,
		"review-find-exceeded-traffic":  true,
		"node-metrics-poll":             true,
		"reset-traffic-daily":           true,
		"reset-traffic-monthly-rolling": true,
		"reset-traffic-weekly":          true,
		"reset-traffic-monthly":         true,
		"prune-node-minute-traffic":     true,
		"geo-url-refresh":               true,
		"reconcile-orphan-users":        true,
		"core-release-import":           true,
		"xray-release-import":           true,
		"node-drawing-check":            true,
		"node-cert-renew":               true,
		"reconcile-core-installations":  true,
		"torrent-observations":          true,
		"prune-history":                 true,
		"near-limits-digest":            true,
	}
	got := make(map[string]bool, len(standSchedules()))
	for _, spec := range standSchedules() {
		if got[spec.name] {
			t.Fatalf("duplicate scheduler job %q", spec.name)
		}
		got[spec.name] = true
	}
	if len(got) != len(want) {
		t.Fatalf("registered %d scheduler jobs, want %d", len(got), len(want))
	}
	for name := range want {
		if !got[name] {
			t.Errorf("scheduler job %q is not registered", name)
		}
	}
}

func TestStandCronInventory(t *testing.T) {
	want := map[string]string{
		"reset-traffic-daily": "5 0 * * *", "reset-traffic-monthly-rolling": "10 0 * * *",
		"reset-traffic-weekly": "15 0 * * 1", "reset-traffic-monthly": "20 0 1 * *",
		"review-find-expired": "*/30 * * * * *", "review-find-exceeded-traffic": "*/45 * * * * *",
		"node-healthcheck-poll": "*/30 * * * * *", "node-metrics-poll": "*/15 * * * * *",
		"torrent-observations": "15,45 * * * * *", "node-stats-poll": "*/30 * * * * *",
		"reconcile-orphan-users": "*/10 * * * *", "prune-node-minute-traffic": "5 * * * *",
		"prune-history": "30 3 * * *", "alert-near-expiry": "0 9 * * *",
		"xray-release-import": "*/10 * * * *", "reconcile-core-installations": "* * * * *",
		"core-release-import": "*/10 * * * *", "geo-url-refresh": "*/10 * * * *",
		"node-cert-renew": "20 * * * *", "node-drawing-check": "40 * * * *",
	}
	if got := len(standSchedules()); got != len(want) {
		t.Fatalf("scheduler inventory has %d entries, want %d", got, len(want))
	}
	for _, spec := range standSchedules() {
		pattern := schedulePattern(spec)
		canonical := spec.name
		if canonical == "near-limits-digest" {
			canonical = "alert-near-expiry"
		}
		if want[canonical] != pattern {
			t.Errorf("%s pattern %q, want %q", spec.name, pattern, want[canonical])
		}
		delete(want, canonical)
	}
	if len(want) != 0 {
		t.Fatalf("unmatched Fastify cron jobs: %v", want)
	}
}

func schedulePattern(s scheduleSpec) string {
	if s.step > 0 {
		if s.step == 60 && s.offset == 0 {
			return "* * * * *"
		}
		if s.offset != 0 {
			return fmt.Sprintf("%d,%d * * * * *", s.offset, s.offset+s.step)
		}
		return fmt.Sprintf("*/%d * * * * *", s.step)
	}
	switch s.calendar {
	case "ten":
		return "*/10 * * * *"
	case "hour":
		return fmt.Sprintf("%d * * * *", s.minute)
	case "day":
		return fmt.Sprintf("%d %d * * *", s.minute, s.hour)
	case "monday":
		return fmt.Sprintf("%d %d * * 1", s.minute, s.hour)
	case "first":
		return fmt.Sprintf("%d %d 1 * *", s.minute, s.hour)
	default:
		return ""
	}
}
