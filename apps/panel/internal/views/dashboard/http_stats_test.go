package dashboard_test

import (
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/views/dashboard"
)

func TestHTTPStatsWindows(t *testing.T) {
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	w := dashboard.NewWindows(start)
	route := "GET /api/users/:id"
	w.Observe(route, 200, 7*time.Millisecond, start)
	w.Observe(route, 403, 13*time.Millisecond, start.Add(time.Millisecond))
	w.Observe(route, 503, 21*time.Millisecond, start.Add(time.Minute))
	report := w.Read("1h", start.Add(time.Minute))
	if len(report.Rows) != 1 || report.Rows[0].Route != route || report.Counts != (dashboard.Counts{Total: 3, OK: 1, ClientErrors: 1, ServerErrors: 1}) ||
		report.P50Ms == nil || *report.P50Ms != 21 || report.P95Ms == nil || *report.P95Ms != 21 || report.PerSecond != .05 {
		t.Fatalf("unexpected summary %+v", report.Description)
	}
	for i, b := range report.Series {
		if b.Observed != (i >= 58) || (i == 59 && b.ServerErrors != 1) {
			t.Fatalf("bucket %d %+v", i, b)
		}
	}
	w.Observe("GET /api/nodes", 204, 41*time.Millisecond, start.Add(time.Hour))
	hour := w.Read("1h", start.Add(time.Hour))
	if hour.Total != 2 || w.Read("24h", start.Add(time.Hour)).Total != 4 {
		t.Fatal("windows lost their independent retention")
	}
	empty := w.Read("7d", start.Add(7*24*time.Hour+time.Hour))
	if empty.Total != 0 || empty.P95Ms != nil || len(empty.Series) != 168 {
		t.Fatal("expired samples remained in the week")
	}
}
