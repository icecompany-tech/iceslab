package journal

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

// Use a separate migrated database: the platform migration test drops panel.
func TestJournalPostgresReplayRollbackAndDeviceRemoval(t *testing.T) {
	dsn := os.Getenv("PANEL_JOURNAL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("PANEL_JOURNAL_TEST_DATABASE_URL is not set")
	}
	ctx := t.Context()
	if err := schema.Up(ctx, dsn); err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	u := uuid.New()
	missing := uuid.New()
	exec(`INSERT INTO users (id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,
	amneziawg_public_key,naive_password,xray_uuid,updated_at) VALUES ($1,$2,$3,$4,'test','test','test','test',$5,now())`,
		u, u.String()[:8], "journal-"+u.String()[:12], uuid.NewString(), uuid.New())
	defer exec("DELETE FROM users WHERE id=$1", u)
	seen := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Minute)
	old := seen.Add(-time.Minute)
	exec("INSERT INTO hwid_user_devices (user_id,hwid,client_family,first_seen_at,last_seen_at) VALUES ($1,'known','original',$2,$2)", u, old)
	hash := subscribers.HWIDDeviceHash(u, "known")
	q := NewQueue(32)
	q.Touch(u, hash, "first")
	q.Touch(u, hash, "before enrollment")
	q.Record(u, "raw", "127.0.0.1", nil)
	q.Record(missing, "raw", "", nil)
	q.Record(u, "plain", "", ptrOf(""))
	q.Enroll(u, subscribers.HWIDDeviceHash(u, "token digest fixture"), "unknown", "family")
	q.Touch(u, hash, "new family")
	b := q.peek()
	for i := range b.Events {
		b.Events[i].At = seen
	}
	defer exec("DELETE FROM panel.subscription_journal_streams WHERE stream_id=$1", b.Stream)
	receiver := store{pool: pool}
	state := func() (int, string, time.Time) {
		t.Helper()
		var count int
		var family string
		var at time.Time
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM subscription_request_history WHERE user_id=$1", u).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, "SELECT client_family,last_seen_at FROM hwid_user_devices WHERE user_id=$1 AND hwid='known'", u).Scan(&family, &at); err != nil {
			t.Fatal(err)
		}
		return count, family, at
	}
	// A rejected second statement must roll back the first touch and fetches.
	b.Events[1].Family = "invalid\x00text"
	receiver.enroll = func(context.Context, pgx.Tx, uuid.UUID, string, string, string) error {
		t.Error("enrollment ran after failed touch")
		return nil
	}
	if receiver.accept(ctx, b) == nil {
		t.Fatal("expected PostgreSQL to reject NUL in text")
	}
	if n, f, at := state(); n != 0 || f != "original" || !at.Equal(old) {
		t.Fatal("failed touch committed partial batch")
	}
	b.Events[1].Family = "before enrollment"
	receiver.enroll = func(ctx context.Context, tx pgx.Tx, id uuid.UUID, _, _, _ string) error {
		var family string
		if err := tx.QueryRow(ctx, "SELECT client_family FROM hwid_user_devices WHERE user_id=$1 AND hwid='known'", id).Scan(&family); err != nil || family != "before enrollment" {
			t.Fatal("touch order across enrollment changed")
		}
		return errors.New("synthetic enrollment rollback")
	}
	if receiver.accept(ctx, b) == nil {
		t.Fatal("expected failed batch")
	}
	if n, f, at := state(); n != 0 || f != "original" || !at.Equal(old) {
		t.Fatal("failed enrollment committed partial batch")
	}
	receiver.enroll = func(ctx context.Context, tx pgx.Tx, _ uuid.UUID, _, _, _ string) error {
		if _, err := tx.Exec(ctx, "CREATE TEMP TABLE journal_commit_test (id int UNIQUE DEFERRABLE INITIALLY DEFERRED) ON COMMIT DROP"); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "INSERT INTO journal_commit_test VALUES (1),(1)"); err != nil {
			t.Fatal(err)
		}
		return nil
	}
	if receiver.accept(ctx, b) == nil {
		t.Fatal("expected deferred commit failure")
	}
	if n, f, at := state(); n != 0 || f != "original" || !at.Equal(old) {
		t.Fatal("failed commit exposed history or touch")
	}
	var calls int
	receiver.enroll = func(context.Context, pgx.Tx, uuid.UUID, string, string, string) error { calls++; return nil }
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if err := receiver.accept(ctx, b); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n, f, at := state(); n != 2 || f != "new family" || !at.Equal(seen) || calls != 1 {
		t.Fatal("concurrent duplicate delivery changed effects")
	}
	var nullAgent, emptyAgent bool
	if err := pool.QueryRow(ctx, `SELECT bool_or(format='raw' AND user_agent IS NULL AND request_ip='127.0.0.1'),
		bool_or(format='plain' AND user_agent='' AND request_ip IS NULL) FROM subscription_request_history WHERE user_id=$1`, u).Scan(&nullAgent, &emptyAgent); err != nil || !nullAgent || !emptyAgent {
		t.Fatal("NULL and explicitly empty headers differ")
	}
	q.confirm(b.Events[len(b.Events)-1].Sequence)
	q.Touch(u, hash, "stale")
	next := q.peek()
	next.Events[0].At = old
	if err := receiver.accept(ctx, next); err != nil {
		t.Fatal(err)
	}
	if _, f, at := state(); f != "new family" || !at.Equal(seen) {
		t.Fatal("late touch overwrote newer observation")
	}
	exec("DELETE FROM hwid_user_devices WHERE user_id=$1", u)
	q.confirm(next.Events[0].Sequence)
	q.Touch(u, hash, "removed")
	if err := receiver.accept(ctx, q.peek()); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM hwid_user_devices WHERE user_id=$1", u).Scan(&count); err != nil || count != 0 {
		t.Fatal("touch resurrected a removed device")
	}

	if err := CheckSchema(ctx, pool); err != nil {
		t.Fatal(err)
	}
	// A stream can lose its leading prefix before the first successful POST.
	small := NewQueue(2)
	defer exec("DELETE FROM panel.subscription_journal_streams WHERE stream_id=$1", small.stream)
	check := func(last, skipped int64, records int) {
		t.Helper()
		var gotLast, gotSkipped int64
		var gotRecords int
		if err := pool.QueryRow(ctx, "SELECT last_sequence, skipped_sequences FROM panel.subscription_journal_streams WHERE stream_id=$1", small.stream).Scan(&gotLast, &gotSkipped); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM subscription_request_history WHERE user_id=$1", u).Scan(&gotRecords); err != nil {
			t.Fatal(err)
		}
		if gotLast != last || gotSkipped != skipped || gotRecords != records {
			t.Fatalf("last=%d skipped=%d records=%d, want %d/%d/%d", gotLast, gotSkipped, gotRecords, last, skipped, records)
		}
	}
	for range 5 {
		small.Record(u, "raw", "", nil)
	}
	first := small.peek()
	if err := receiver.accept(ctx, first); err != nil {
		t.Fatal(err)
	}
	check(5, 3, 4)
	small.confirm(5)
	for range 4 {
		small.Record(u, "raw", "", nil)
	}
	second := small.peek()
	for range 2 {
		wg.Go(func() {
			if err := receiver.accept(ctx, second); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	check(9, 5, 6)
	// An old batch cannot repair an already skipped prefix or double count it.
	if err := receiver.accept(ctx, first); err != nil {
		t.Fatal(err)
	}
	small.Record(u, "raw", "", nil)
	if err := receiver.accept(ctx, small.peek()); err != nil {
		t.Fatal(err)
	}
	check(10, 5, 7)
}
