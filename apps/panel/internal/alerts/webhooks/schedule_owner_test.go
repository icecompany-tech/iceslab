package webhooks

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

// Keep the real failure observable without racing the retry scheduler.
type digestTestRetry struct{}

func (digestTestRetry) NextRetry(*rivertype.JobRow) time.Time { return time.Now().Add(time.Hour) }

type digestReceiver struct {
	calls   atomic.Int32
	entered chan struct{}
	release chan struct{}
}

func (r *digestReceiver) SendDigest(ctx context.Context, text string) error {
	switch r.calls.Add(1) {
	case 1:
		if text != "original" {
			return errors.New("wrong snapshot")
		}
		close(r.entered)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.release:
			return nil
		}
	case 2:
		if text == "next period" {
			return errors.New("synthetic rejection")
		}
	case 3:
		if text == "next period" {
			return nil
		}
	}
	return errors.New("unexpected delivery")
}

// The old producer receives no usable acknowledgment across the handoff.
// The parent learns about the first enqueue solely from committed DB state.
// No Telegram client is used for delivery.
func TestScheduleOwnerChanged(t *testing.T) {
	const env = "ICESLAB_SCHEDULE_OWNER_TEST_DATABASE_URL"
	dsn := os.Getenv(env)
	if dsn == "" {
		t.Skip("requires isolated iceslab_schedule_owner_test")
	}
	u, e := url.Parse(dsn)
	if e != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/iceslab_schedule_owner_test" || u.RawQuery != "sslmode=disable" || u.Fragment != "" {
		t.Fatal("expected dedicated loopback scheduler database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	db, e := pgxpool.New(ctx, dsn)
	if e != nil {
		t.Fatal("open scheduler fixture")
	}
	defer db.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	slot := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	var correct bool
	if db.QueryRow(ctx, "select current_database()='iceslab_schedule_owner_test' AND inet_server_addr()='127.0.0.1'::inet").Scan(&correct) != nil || !correct {
		t.Fatal("wrong scheduler fixture")
	}
	producer := func() *Queue {
		q, err := NewQueue(db, settings.Notifications{TelegramToken: "fixture", TelegramChat: "fixture-chat"}, log)
		if err != nil || q.chatID == "" {
			t.Fatal("create producer")
		}
		return q
	}
	const flag = "ICESLAB_TEST_PRIOR_SCHEDULE_OWNER"
	if os.Getenv(flag) == "1" {
		q := producer()
		if q.EnqueueNearLimitsDigest(ctx, "original", slot) != nil {
			t.Fatal("initial enqueue")
		}
		// Simulate losing the caller's response after commit. Replay once during
		// delivery and once after the replacement has observed completion.
		for _, step := range []byte{1, 2} {
			var b [1]byte
			if _, err := io.ReadFull(os.Stdin, b[:]); err != nil || b[0] != step || q.EnqueueNearLimitsDigest(ctx, "old producer", slot) != nil {
				t.Fatal("late producer replay")
			}
			if _, err := os.Stdout.Write(b[:]); err != nil {
				t.Fatal("old producer signal")
			}
		}
		return
	}
	if schema.UpMemberships(ctx, db, log) != nil {
		t.Fatal("migrate notification queue")
	}
	if db.QueryRow(ctx, "SELECT NOT EXISTS(SELECT FROM panel.river_job)").Scan(&correct) != nil || !correct {
		t.Fatal("expected fresh queue")
	}
	q := producer()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal("test executable")
	}
	childCtx, stopChild := context.WithCancel(ctx)
	defer stopChild()
	cmd := exec.CommandContext(childCtx, exe, "-test.run=^TestScheduleOwnerChanged$", "-test.timeout=45s")
	cmd.Env = []string{env + "=" + dsn, flag + "=1"}
	for _, k := range []string{"PGUSER", "PGPASSWORD", "SystemRoot", "TEMP", "TMP"} {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal("producer input")
	}
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		t.Fatal("start original producer")
	}
	defer func() {
		stopChild()
		if cmd.ProcessState == nil {
			_ = cmd.Wait()
		}
	}()
	replay := func(step byte) {
		t.Helper()
		if _, err := in.Write([]byte{step}); err != nil {
			t.Fatal("wake original producer")
		}
		var b [1]byte
		if _, err := io.ReadFull(out, b[:]); err != nil || b[0] != step {
			t.Fatal("prior owner did not replay")
		}
	}
	check := func(day time.Time, state, text string, attempt int, prior int64) int64 {
		t.Helper()
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			var n, id int64
			var exact bool
			err := db.QueryRow(ctx, `SELECT count(*),coalesce(min(id),0),
    coalesce(bool_and(queue='notifications' AND state::text=$3 AND args->>'text'=$4 AND attempt=$5
      AND CASE WHEN $3='retryable' OR attempt=2 THEN cardinality(errors)=1 AND errors[1]->>'error'='deliver near-limits digest: synthetic rejection'
               ELSE coalesce(cardinality(errors),0)=0 END),false)
    FROM panel.river_job WHERE kind='near_limits_digest' AND args->>'recipient'=$1 AND args->>'day'=$2`,
				q.chatID, day.UTC().Format("2006-01-02"), state, text, attempt).Scan(&n, &id, &exact)
			if err != nil || n > 1 || (prior != 0 && id != prior) {
				t.Fatalf("digest identity at %s query=%t count=%d", state, err != nil, n)
			}
			if n == 1 && id > 0 && exact {
				return id
			}
			select {
			case <-ctx.Done():
				t.Fatalf("missing %s digest", state)
			case <-tick.C:
			}
		}
	}
	id := check(slot, "available", "original", 0, 0)
	repeat := func() {
		t.Helper()
		if q.EnqueueNearLimitsDigest(ctx, "replacement", slot.In(time.FixedZone("UTC-10", -10*3600))) != nil {
			t.Fatal("new owner replay")
		}
	}
	repeat()
	check(slot, "available", "original", 0, id)
	receiver := &digestReceiver{entered: make(chan struct{}), release: make(chan struct{})}
	workers := river.NewWorkers()
	river.AddWorker(workers, &nearLimitsWorker{pool: db, chatID: q.chatID, chat: receiver})
	consumer, err := river.NewClient(riverpgxv5.New(db), &river.Config{Schema: "panel", Logger: log, Workers: workers, Queues: map[string]river.QueueConfig{queueName: {MaxWorkers: 2}}, RetryPolicy: digestTestRetry{}})
	if err != nil || consumer.Start(ctx) != nil {
		t.Fatal("start digest worker")
	}
	stopConsumer := func() {
		shutdown, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		if consumer.StopAndCancel(shutdown) != nil {
			t.Error("stop digest worker")
		}
	}
	stopped := false
	defer func() {
		if !stopped {
			stopConsumer()
		}
	}()
	select {
	case <-ctx.Done():
		t.Fatal("missing receiver")
	case <-receiver.entered:
	}
	replay(1)
	repeat()
	check(slot, "running", "original", 1, id)
	close(receiver.release)
	check(slot, "completed", "original", 1, id)
	replay(2)
	repeat()
	_ = in.Close()
	if cmd.Wait() != nil {
		t.Fatal("old producer failed")
	}
	check(slot, "completed", "original", 1, id)
	if receiver.calls.Load() != 1 {
		t.Fatal("duplicate digest")
	}
	next := slot.AddDate(0, 0, 1)
	if q.EnqueueNearLimitsDigest(ctx, "next period", next) != nil {
		t.Fatal("enqueue next period")
	}
	failed := check(next, "retryable", "next period", 1, 0)
	if failed <= id || q.EnqueueNearLimitsDigest(ctx, "retry via producer", next) != nil {
		t.Fatal("replay during failure")
	}
	check(next, "retryable", "next period", 1, failed)
	// Retry the failed delivery explicitly, without repeating the scheduled
	// computation. The successful second attempt must retain its first error.
	retried, err := consumer.JobRetry(ctx, failed)
	if err != nil || retried == nil || retried.ID != failed {
		t.Fatal("retry existing notification")
	}
	check(next, "completed", "next period", 2, failed)
	replayErr := q.EnqueueNearLimitsDigest(ctx, "after retry", next)
	if replayErr != nil {
		t.Fatal("replay after retry")
	}
	check(next, "completed", "next period", 2, failed)
	check(slot, "completed", "original", 1, id)
	var count int
	if db.QueryRow(ctx, "SELECT count(*) FROM panel.river_job WHERE kind='near_limits_digest'").Scan(&count) != nil || count != 2 || receiver.calls.Load() != 3 {
		t.Fatal("wrong total deliveries")
	}
	stopConsumer()
	stopped = true
	checkDigestResponseLoss(t, ctx, db, next.AddDate(0, 0, 1))
}
