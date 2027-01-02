package queues

import (
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The webhook scenarios invoke this observer against the real job before they
// allow River or the scheduler to advance to the next attempt.
func TestScheduleDigestQueueView(t *testing.T) {
	dsn := os.Getenv("ICESLAB_DIGEST_QUEUE_VIEW_TEST_DSN")
	if dsn == "" {
		t.Skip("requires an active isolated digest fixture")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Port() == "" ||
		(u.Path != "/iceslab_digest_crash_test" && u.Path != "/iceslab_schedule_owner_test") ||
		u.RawQuery != "sslmode=disable" || u.Fragment != "" {
		t.Fatal("expected dedicated loopback digest database")
	}
	job := os.Getenv("ICESLAB_DIGEST_QUEUE_VIEW_TEST_JOB")
	id, err := strconv.ParseInt(job, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != job {
		t.Fatal("invalid digest fixture job")
	}
	attempt, err := strconv.Atoi(os.Getenv("ICESLAB_DIGEST_QUEUE_VIEW_TEST_ATTEMPT"))
	if err != nil || (attempt != 1 && attempt != 2) {
		t.Fatal("invalid digest fixture attempt")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" || len(cfg.ConnConfig.Fallbacks) != 0 {
		t.Fatal("invalid digest fixture connection")
	}
	cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	ctx := t.Context()
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("connect to digest fixture")
	}
	defer db.Close()
	var isolated bool
	if db.QueryRow(ctx, "SELECT current_database()=$1 AND inet_server_addr()='127.0.0.1'::inet", strings.TrimPrefix(u.Path, "/")).Scan(&isolated) != nil || !isolated {
		t.Fatal("wrong digest fixture database")
	}
	rows, summary, err := NewStore(db).Jobs(ctx, "notifications", "failed", 0)
	if err != nil || summary.Failed != 1 || len(rows) != 1 || rows[0].ID != job ||
		rows[0].Operation != "near_limits_digest" || rows[0].Target != nil || rows[0].Attempts != attempt ||
		rows[0].Reason == nil || *rows[0].Reason != "delivery_unknown" {
		t.Fatal("wrong operator projection for the interrupted digest")
	}
}
