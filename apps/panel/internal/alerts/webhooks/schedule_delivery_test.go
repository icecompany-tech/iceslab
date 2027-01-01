package webhooks

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/telegram"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Exercise the actual transport, worker registration and River state changes.
// Both processes above have stopped before this independent receiver starts.
func checkDigestResponseLoss(t *testing.T, ctx context.Context, db *pgxpool.Pool, slot time.Time) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := settings.Notifications{TelegramToken: "local-fixture", TelegramChat: "local-recipient"}
	q, err := NewQueue(db, cfg, log)
	if err != nil || q.chatID == "" {
		t.Fatal("configure local digest sender")
	}
	var received atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Chat string `json:"chat_id"`
			Text string `json:"text"`
		}
		if r.Method != http.MethodPost || r.URL.Path != "/botlocal-fixture/sendMessage" || json.NewDecoder(r.Body).Decode(&body) != nil || body.Chat != cfg.TelegramChat || body.Text != "accepted once" {
			t.Error("unexpected notification")
			w.WriteHeader(400)
			return
		}
		// The receiver commits, then the client sees EOF before any status line.
		received.Add(1)
		conn, _, e := http.NewResponseController(w).Hijack()
		if e != nil {
			t.Error("hijack local response")
			return
		}
		_ = conn.Close()
	}))
	defer srv.Close()
	client, e := workerClient(db, log, &deliveryWorker{chatID: q.chatID, chat: telegram.NewAt(srv.URL, cfg.TelegramToken, cfg.TelegramChat, log)})
	if e != nil || client.Start(ctx) != nil {
		t.Fatal("start local delivery worker")
	}
	defer func() {
		stop, release := context.WithTimeout(context.Background(), 5*time.Second)
		defer release()
		if client.StopAndCancel(stop) != nil {
			t.Error("stop local worker")
		}
	}()
	if q.EnqueueNearLimitsDigest(ctx, "accepted once", slot) != nil {
		t.Fatal("submit local digest")
	}
	wait := func(attempt int) int64 {
		t.Helper()
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			var n, id int64
			var state string
			var count int
			if db.QueryRow(ctx, `SELECT count(*),coalesce(min(id),0),coalesce(min(state::text),''),coalesce(max(attempt),0)
    FROM panel.river_job WHERE kind='near_limits_digest' AND args->>'recipient'=$1 AND args->>'day'=$2`, q.chatID, slot.UTC().Format("2006-01-02")).Scan(&n, &id, &state, &count) != nil || n != 1 || count > attempt {
				t.Fatalf("unexpected attempts expected=%d seen=%d deliveries=%d rows=%d", attempt, count, received.Load(), n)
			}
			if count == attempt && (state == "cancelled" || state == "retryable" || state == "discarded" || state == "completed") {
				var valid bool
				if state != "cancelled" || db.QueryRow(ctx, `SELECT EXISTS(
SELECT FROM panel.near_limits_receipts r JOIN panel.river_job j ON j.id=r.job_id
 WHERE j.id=$1 AND r.attempt=1 AND r.recipient=j.args->>'recipient'
 AND r.day=(j.args->>'day')::date AND r.state='unknown'
 AND j.errors[cardinality(j.errors)]->>'error' LIKE '%daily digest delivery unconfirmed%')`, id).Scan(&valid) != nil || !valid {
					t.Fatalf("ambiguous attempt lost its receipt or cancellation reason state=%s", state)
				}
				checkDigestOperatorView(t, ctx, db.Config().ConnString(), id, attempt)
				return id
			}
			select {
			case <-ctx.Done():
				t.Fatal("wait for lost reply")
			case <-tick.C:
			}
		}
	}
	id := wait(1)
	if received.Load() != 1 {
		t.Fatal("missing initial delivery")
	}
	if _, e := client.JobRetry(ctx, id); e != nil {
		t.Fatal("force retry after ambiguous delivery")
	}
	if wait(2) != id || received.Load() != 1 {
		t.Fatalf("repeated accepted delivery count=%d", received.Load())
	}
	if q.EnqueueNearLimitsDigest(ctx, "changed snapshot", slot) != nil {
		t.Fatal("replay after lost response")
	}
	if wait(2) != id || received.Load() != 1 {
		t.Fatal("same-day producer bypassed receipt")
	}

	// After River retention, the receipt must still prevent another send.
	for i, state := range []string{"sending", "confirmed"} {
		next := slot.AddDate(0, 0, i+1)
		day := next.UTC().Format(time.DateOnly)
		if _, err := db.Exec(ctx, `INSERT INTO panel.near_limits_receipts(recipient,day,job_id,attempt,state)
 VALUES($1,$2::text::date,$3,1,$4)`, q.chatID, day, id+100+int64(i), state); err != nil {
			t.Fatal("seed retained attempt")
		}
		if q.EnqueueNearLimitsDigest(ctx, "accepted once", next) != nil {
			t.Fatal("submit after retention")
		}
		want := "completed"
		if state == "sending" {
			want = "cancelled"
		}
		for {
			var ok bool
			if db.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(j.state::text=$3 AND j.attempt=1 AND r.state=$4 AND j.id<>r.job_id)
 FROM panel.river_job j JOIN panel.near_limits_receipts r ON r.recipient=j.args->>'recipient' AND r.day=(j.args->>'day')::date
 WHERE j.kind='near_limits_digest' AND r.recipient=$1 AND r.day=$2::text::date`, q.chatID, day, want, state).Scan(&ok) != nil || received.Load() != 1 {
				t.Fatal("replayed retained attempt")
			}
			if ok {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal("wait for retained receipt")
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
}

// Keep the operator projection in its own package. The observer reads the
// running scenario's database before we advance the delivery to its next attempt.
func checkDigestOperatorView(t *testing.T, ctx context.Context, dsn string, id int64, attempt int) {
	t.Helper()
	binary := os.Getenv("ICESLAB_DIGEST_QUEUE_VIEW_TEST_BINARY")
	if !filepath.IsAbs(binary) {
		t.Fatal("expected absolute path to the digest queue view test binary")
	}
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestScheduleDigestQueueView$", "-test.v", "-test.timeout=10s")
	cmd.Env = []string{
		"ICESLAB_DIGEST_QUEUE_VIEW_TEST_DSN=" + dsn,
		"ICESLAB_DIGEST_QUEUE_VIEW_TEST_JOB=" + strconv.FormatInt(id, 10),
		"ICESLAB_DIGEST_QUEUE_VIEW_TEST_ATTEMPT=" + strconv.Itoa(attempt),
	}
	for _, key := range []string{"PGUSER", "PGPASSWORD", "SystemRoot", "TEMP", "TMP"} {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	output, err := cmd.CombinedOutput()
	if err != nil || !bytes.Contains(output, []byte("--- PASS: TestScheduleDigestQueueView (")) {
		t.Fatalf("missing delivery uncertainty in operator view at attempt %d", attempt)
	}
}
