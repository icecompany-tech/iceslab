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
