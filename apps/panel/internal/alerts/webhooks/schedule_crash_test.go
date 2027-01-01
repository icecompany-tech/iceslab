package webhooks

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/telegram"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/views/queues"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
)

// Kill only our own worker while the loopback receiver withholds the reply.
// River must rescue the actual running job, with no manual JobRetry or SQL
// changes to attempts, timestamps or receipts.
func TestScheduleDigestCrash(t *testing.T) {
	const env = "ICESLAB_DIGEST_CRASH_TEST_DATABASE_URL"
	const portEnv = "ICESLAB_TEST_DIGEST_RECEIVER_PORT"
	dsn := os.Getenv(env)
	if dsn == "" {
		t.Skip("requires isolated iceslab_digest_crash_test")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/iceslab_digest_crash_test" || u.RawQuery != "sslmode=disable" || u.Fragment != "" {
		t.Fatal("expected dedicated loopback database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Second)
	defer cancel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("connect to digest fixture")
	}
	defer db.Close()
	var isolated bool
	if db.QueryRow(ctx, `SELECT current_database()='iceslab_digest_crash_test' AND inet_server_addr()='127.0.0.1'::inet`).Scan(&isolated) != nil || !isolated {
		t.Fatal("wrong database")
	}
	cfg := settings.Notifications{TelegramToken: "crash-fixture", TelegramChat: "local-recipient"}
	q, err := NewQueue(db, cfg, log)
	if err != nil || q.chatID == "" {
		t.Fatal("configure digest")
	}
	if raw, present := os.LookupEnv(portEnv); present {
		port, err := strconv.ParseUint(raw, 10, 16)
		if err != nil || port == 0 || strconv.FormatUint(port, 10) != raw {
			t.Fatal("invalid loopback receiver")
		}
		sender := telegram.NewAt("http://127.0.0.1:"+raw, cfg.TelegramToken, cfg.TelegramChat, log)
		worker, err := workerClient(db, log, &deliveryWorker{chatID: q.chatID, chat: sender})
		if err != nil || worker.Start(ctx) != nil {
			t.Fatal("start child")
		}
		<-ctx.Done()
		t.Fatal("child outlived crash test")
	}
	if schema.UpMemberships(ctx, db, log) != nil || db.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM panel.river_job) AND NOT EXISTS(SELECT FROM panel.river_leader) AND NOT EXISTS(SELECT FROM panel.near_limits_receipts)`).Scan(&isolated) != nil || !isolated {
		t.Fatal("expected fresh notification fixture")
	}
	slot := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	var first, second atomic.Int32
	accepted := make(chan struct{})
	disconnected := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Chat string `json:"chat_id"`
			Text string `json:"text"`
		}
		if r.Method != http.MethodPost || r.URL.Path != "/botcrash-fixture/sendMessage" || json.NewDecoder(r.Body).Decode(&body) != nil || body.Chat != cfg.TelegramChat {
			t.Error("wrong local receiver")
			w.WriteHeader(400)
			return
		}
		switch body.Text {
		case "first":
			if first.Add(1) != 1 {
				t.Error("duplicate accepted digest")
				w.WriteHeader(409)
				return
			}
			close(accepted)
			select {
			case <-r.Context().Done():
				close(disconnected)
			case <-ctx.Done():
				t.Error("connection not closed")
			}
		case "next":
			second.Add(1)
			_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":72}}`)
		default:
			t.Error("wrong snapshot")
			w.WriteHeader(400)
		}
	}))
	defer func() { cancel(); srv.Close() }()
	endpoint, err := url.Parse(srv.URL)
	if err != nil || endpoint.Hostname() != "127.0.0.1" || endpoint.Port() == "" {
		t.Fatal("non-loopback receiver")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal("locate fixture binary")
	}
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestScheduleDigestCrash$", "-test.timeout=90s")
	cmd.Env = []string{env + "=" + dsn, portEnv + "=" + endpoint.Port()}
	for _, key := range []string{"PGUSER", "PGPASSWORD", "SystemRoot", "TEMP", "TMP"} {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	if cmd.Start() != nil {
		t.Fatal("launch isolated worker")
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	wait := func(label string, ready func() bool) {
		t.Helper()
		tick := time.NewTicker(30 * time.Millisecond)
		defer tick.Stop()
		for !ready() {
			select {
			case <-ctx.Done():
				t.Fatal(label)
			case <-tick.C:
			}
		}
	}
	var prior string
	wait("child not elected", func() bool {
		return db.QueryRow(ctx, `SELECT leader_id FROM panel.river_leader WHERE expires_at>clock_timestamp()`).Scan(&prior) == nil && prior != ""
	})
	if q.EnqueueNearLimitsDigest(ctx, "first", slot) != nil {
		t.Fatal("initial digest")
	}
	select {
	case <-accepted:
	case <-ctx.Done():
		t.Fatal("missing accepted request")
	}
	if cmd.Process.Kill() != nil || cmd.Wait() == nil || cmd.ProcessState == nil || ctx.Err() != nil {
		t.Fatal("child did not terminate on command")
	}
	select {
	case <-disconnected:
	case <-ctx.Done():
		t.Fatal("missing disconnect")
	}
	var jobID int64
	if db.QueryRow(ctx, `SELECT j.id FROM panel.river_job j JOIN panel.near_limits_receipts r ON r.job_id=j.id
 WHERE j.state='running' AND j.attempt=1 AND j.attempted_by=ARRAY[$1]::text[] AND r.state='sending' AND r.attempt=1
 AND r.recipient=$2 AND r.day=$3::text::date AND j.kind='near_limits_digest' AND j.queue='notifications'`, prior, q.chatID, slot.Format(time.DateOnly)).Scan(&jobID) != nil || jobID <= 0 || first.Load() != 1 {
		t.Fatal("missing interrupted in-flight attempt")
	}
	if q.EnqueueNearLimitsDigest(ctx, "late producer", slot) != nil {
		t.Fatal("replay producer")
	}
	// Shorten the rescue horizon only on the replacement client.
	workers := river.NewWorkers()
	river.AddWorker(workers, &nearLimitsWorker{pool: db, chatID: q.chatID, chat: telegram.NewAt(srv.URL, cfg.TelegramToken, cfg.TelegramChat, log)})
	next, err := river.NewClient(riverpgxv5.New(db), &river.Config{Schema: "panel", Logger: log, Workers: workers, Queues: map[string]river.QueueConfig{queueName: {MaxWorkers: 1}}, JobTimeout: 2 * time.Second, RescueStuckJobsAfter: 3 * time.Second, JobStuckThreshold: time.Second})
	if err != nil || next.ID() == prior || next.Start(ctx) != nil {
		t.Fatal("start replacement")
	}
	defer func() {
		stop, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		if next.StopAndCancel(stop) != nil {
			t.Error("stop replacement")
		}
	}()
	wait("missing automatic River rescue", func() bool {
		var ok bool
		if db.QueryRow(ctx, `SELECT j.state='cancelled' AND j.attempt=2 AND j.attempted_by=ARRAY[$2,$3]::text[]
    AND cardinality(j.errors)=2 AND j.errors[1]->>'error'='Stuck job rescued by JobRescuer'
    AND j.errors[2]->>'error' LIKE '%daily digest delivery unconfirmed%'
    AND EXISTS(SELECT FROM panel.river_leader WHERE leader_id=$3 AND expires_at>clock_timestamp())
    FROM panel.river_job j WHERE id=$1`, jobID, prior, next.ID()).Scan(&ok) != nil || first.Load() != 1 {
			t.Fatal("rescue changed original delivery")
		}
		return ok
	})
	rows, summary, err := queues.NewStore(db).Jobs(ctx, "notifications", "failed", 0)
	if err != nil || len(rows) != 1 || summary.Failed != 1 || rows[0].ID != strconv.FormatInt(jobID, 10) || rows[0].Reason == nil || *rows[0].Reason != "delivery_unknown" {
		t.Fatal("missing crash in operator view")
	}
	if q.EnqueueNearLimitsDigest(ctx, "next", slot.AddDate(0, 0, 1)) != nil {
		t.Fatal("enqueue next UTC day")
	}
	wait("next day never delivered", func() bool {
		var ok bool
		return db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM panel.near_limits_receipts r JOIN panel.river_job j ON j.id=r.job_id WHERE r.state='confirmed' AND j.state='completed' AND j.attempt=1 AND r.attempt=1 AND r.recipient=$1 AND r.day=$2::text::date)`, q.chatID, slot.AddDate(0, 0, 1).Format(time.DateOnly)).Scan(&ok) == nil && ok
	})
	var saved bool
	if db.QueryRow(ctx, `SELECT (SELECT count(*)=2 FROM panel.river_job) AND count(*)=2 AND count(*) FILTER(WHERE job_id=$1 AND attempt=1 AND state='unknown' AND recipient=$2 AND day=$3::text::date)=1 FROM panel.near_limits_receipts`, jobID, q.chatID, slot.Format(time.DateOnly)).Scan(&saved) != nil || !saved || first.Load() != 1 || second.Load() != 1 {
		t.Fatal("interrupted receipt or next day inconsistent")
	}
}
