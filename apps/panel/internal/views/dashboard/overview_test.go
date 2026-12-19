package dashboard

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	meter "github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract/overview/sqlcgen"
)

func TestFinalizedDaysAreIndependentFromSparseUsage(t *testing.T) {
	today := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	rows := make([]meter.CompletedDaysRow, 60)
	for i := range rows {
		rows[i] = meter.CompletedDaysRow{DateKey: today.AddDate(0, 0, i-60).Format(time.DateOnly), TotalBytes: 20, ToUsersBytes: new(int64(7)), FromUsersBytes: new(int64(13))}
	}
	result := completedTraffic(today, rows)
	if len(result["dailyComparison"].([]map[string]any)) != 30 || result["monthlyDirections"].(map[string]int64)["toUsers"] != 210 {
		t.Fatal(result)
	}
	missingPrevious := completedTraffic(today, rows[1:])
	if missingPrevious["dailyComparison"] != nil || missingPrevious["monthlyDirections"] == nil {
		t.Fatal(missingPrevious)
	}
	rows[57].ToUsersBytes = nil
	missingDirection := completedTraffic(today, rows)
	if missingDirection["dailyComparison"] == nil || missingDirection["monthlyDirections"] != nil {
		t.Fatal(missingDirection)
	}
	rows[57].TotalBytes = 1 << 62
	rows[58].TotalBytes = 1 << 62
	if unsafe := completedTraffic(today, rows); len(unsafe) != 0 {
		t.Fatal(unsafe)
	}
}

func TestTrafficSeriesMeasuredZeroGapAndReset(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("PANEL_TEST_DATABASE_URL is required")
		}
		t.Skip("PANEL_TEST_DATABASE_URL is not set")
	}
	ctx := t.Context()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	node := uuid.New()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if _, err := db.Exec(context.Background(), "DELETE FROM node_usage_history WHERE node_id=$1", node); err != nil {
			t.Error(err)
		}
		_, err := db.Exec(context.Background(), "DELETE FROM nodes WHERE id=$1", node)
		if err != nil {
			t.Error(err)
		}
	})
	exec("INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at) VALUES($1,$2,($2::varchar || '.invalid'),'fixture',now())", node, "dash-"+node.String())
	// Historical windows keep these observations separate from normal data and other test fixtures.
	end := time.Date(1911, 3, 15, 0, 0, 0, 0, time.UTC)
	o := NewOverview(db, nil, kernel.FixedClock(end.Add(4*time.Second)))
	exec("INSERT INTO node_minute_traffic(node_id,minute,bytes) VALUES($1,$2,0),($1,$3,9),($1,$4,99)", node, end.Add(-2*time.Minute), end.Add(-time.Minute), end)
	minute, err := o.series(ctx, "1h")
	if err != nil {
		t.Fatal(err)
	}
	if len(minute.Points) != 60 || minute.Points[57].Bytes != nil || minute.Points[58].Bytes == nil || *minute.Points[58].Bytes != 0 || *minute.Points[59].Bytes != 9 || minute.CanCompareTotals {
		t.Fatal(minute)
	}
	exec("INSERT INTO node_usage_history(node_id,hour,download_bytes,upload_bytes) SELECT $1,slot,0,0 FROM generate_series($2::timestamptz,$3::timestamptz, interval '1 hour') AS slot", node, end.Add(-14*24*time.Hour), end.Add(-time.Hour))
	lookup := func() trafficSeries {
		t.Helper()
		s, err := o.series(ctx, "7d")
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := lookup(); !s.CanCompareTotals || *s.Points[0].Bytes != 0 {
		t.Fatal(s)
	}
	exec("DELETE FROM node_usage_history WHERE node_id=$1 AND hour=$2", node, end.Add(-time.Hour))
	if s := lookup(); s.CanCompareTotals || *s.Points[6].Bytes != 0 {
		t.Fatal(s)
	}
	exec("INSERT INTO node_usage_history(node_id,hour,download_bytes) VALUES($1,$2,9007199254740992)", node, end.Add(-time.Hour))
	if s := lookup(); s.CanCompareTotals || *s.Points[6].Bytes <= maxSafeBytes {
		t.Fatal(s)
	}
}
