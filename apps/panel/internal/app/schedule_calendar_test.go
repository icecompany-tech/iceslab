package app

import (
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
