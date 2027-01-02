package webhooks

import (
	"context"
	"io"
	"log/slog"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

type legacyNearLimitsDigest struct {
	Text      string `json:"text"`
	Recipient string `json:"recipient"`
	Day       string `json:"day"`
}

func (legacyNearLimitsDigest) Kind() string { return "near_limits_digest" }

func TestNearLimitsRiverReplayAfterProducerRestart(t *testing.T) {
	dsn := os.Getenv("ICESLAB_NEAR_LIMITS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh loopback iceslab_near_limits_test PostgreSQL database")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" ||
		u.Port() == "" || u.Path != "/iceslab_near_limits_test" || u.RawQuery != "sslmode=disable" || u.Fragment != "" {
		t.Fatal("expected a dedicated loopback iceslab_near_limits_test database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	open := func() *pgxpool.Pool {
		t.Helper()
		db, err := pgxpool.New(ctx, dsn)
		if err != nil {
			t.Fatal("open near-limits test database")
		}
		t.Cleanup(db.Close)
		return db
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	db := open()
	var fresh bool
	if err := db.QueryRow(ctx, "SELECT current_database() = 'iceslab_near_limits_test' AND to_regnamespace('panel') IS NULL").Scan(&fresh); err != nil || !fresh {
		t.Fatal("expected fresh near-limits database")
	}
	if err := schema.UpMemberships(ctx, db, logger); err != nil {
		t.Fatal("bootstrap near-limits database")
	}
	makeProducer := func(db *pgxpool.Pool, chat string) *Queue {
		t.Helper()
		q, err := NewQueue(db, settings.Notifications{TelegramToken: "fixture", TelegramChat: chat}, logger)
		if err != nil {
			t.Fatal("create near-limits producer")
		}
		return q
	}
	enqueue := func(q *Queue, text string, slot time.Time) {
		t.Helper()
		if err := q.EnqueueNearLimitsDigest(ctx, text, slot); err != nil {
			t.Fatal("enqueue near-limits digest")
		}
	}
	slot := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	first := makeProducer(db, "fixture-chat")
	// A committed enqueue whose acknowledgment the scheduler cannot use.
	enqueue(first, "first snapshot", slot)
	db.Close()

	db = open()
	restarted := makeProducer(db, "fixture-chat")
	enqueue(restarted, "changed snapshot", slot.In(time.FixedZone("UTC-10", -10*3600)))
	assertDigest := func(q *Queue, slot time.Time, want string) {
		t.Helper()
		var count int
		var text string
		if err := db.QueryRow(ctx, `SELECT count(*), COALESCE(min(args->>'text'), '')
			FROM panel.river_job WHERE kind = 'near_limits_digest' AND args->>'recipient' = $1 AND args->>'day' = $2`,
			q.chatID, slot.UTC().Format("2006-01-02")).Scan(&count, &text); err != nil {
			t.Fatal("read near-limits River rows")
		}
		if count != 1 || text != want {
			t.Fatalf("expected one retained digest with the original snapshot, row count = %d", count)
		}
	}
	assertDigest(restarted, slot, "first snapshot")

	otherChat := makeProducer(db, "other-fixture-chat")
	enqueue(otherChat, "other recipient", slot)
	assertDigest(otherChat, slot, "other recipient")
	nextDay := slot.AddDate(0, 0, 1)
	enqueue(restarted, "next day", nextDay)
	assertDigest(restarted, nextDay, "next day")

	// A digest already queued by a binary that hashed the entire JSON payload.
	legacyDay := slot.AddDate(0, 0, -1)
	legacy := legacyNearLimitsDigest{Text: "legacy snapshot", Recipient: restarted.chatID, Day: legacyDay.Format("2006-01-02")}
	old, err := restarted.client.Insert(ctx, legacy, &river.InsertOpts{Queue: queueName, UniqueOpts: river.UniqueOpts{ByArgs: true}})
	if err != nil {
		t.Fatal("insert legacy digest fixture")
	}
	if _, err := db.Exec(ctx, "UPDATE panel.river_job SET state = 'completed', finalized_at = now() WHERE id = $1", old.Job.ID); err != nil {
		t.Fatal("mark legacy job completed")
	}
	enqueue(restarted, "recomputed legacy snapshot", legacyDay)
	assertDigest(restarted, legacyDay, "legacy snapshot")

	// Two producers can both miss the lookup. Exercise the insert boundary
	// directly so the compatibility lookup cannot mask a wrong unique key.
	racingDay := slot.AddDate(0, 0, 2)
	args := nearLimitsDelivery{Text: "initial race snapshot", Recipient: restarted.chatID, Day: racingDay.Format("2006-01-02")}
	opts := &river.InsertOpts{Queue: queueName, UniqueOpts: river.UniqueOpts{ByArgs: true}}
	winner, err := restarted.client.Insert(ctx, args, opts)
	if err != nil {
		t.Fatal("insert first racing digest")
	}
	args.Text = "second race snapshot"
	duplicate, err := restarted.client.Insert(ctx, args, opts)
	if err != nil || !duplicate.UniqueSkippedAsDuplicate || duplicate.Job.ID != winner.Job.ID {
		t.Fatal("River insert did not deduplicate different snapshots")
	}
	assertDigest(restarted, racingDay, "initial race snapshot")
}
