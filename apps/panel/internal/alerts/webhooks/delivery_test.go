package webhooks

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/telegram"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/webhook"
)

func TestChatSendsExactFastifyText(t *testing.T) {
	const id = "1674b025-88a6-4e10-981d-7af1987dee05"
	messages := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Text string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		messages <- body.Text
	}))
	defer server.Close()
	cfg := settings.Notifications{TelegramToken: "test", TelegramChat: "1"}
	w := deliveryWorker{hooks: webhook.New(nil, ""), chat: telegram.NewAt(server.URL, cfg.TelegramToken, cfg.TelegramChat, slog.Default()), chatID: telegramID(cfg)}
	for _, tt := range []struct{ to, want string }{{"limited", "\xf0\x9f\x93\x8a *User limited*"}, {"expired", "\xe2\x8f\xb3 *User expired*"}} {
		a := userDelivery{Event: statusChanged, Recipient: w.chatID, UserID: uuid.MustParse(id), From: "active", To: tt.to}
		if err := w.Work(t.Context(), &river.Job[userDelivery]{Args: a}); err != nil {
			t.Fatal(err)
		}
		if got := <-messages; got != tt.want+"\nuserId: `"+id+"`\nprevious: active" {
			t.Errorf("wrong Telegram bytes %x", got)
		}
	}
	changed := cfg
	changed.TelegramChat = "other"
	w.chatID = telegramID(changed)
	a := userDelivery{Event: statusChanged, Recipient: telegramID(cfg), UserID: uuid.MustParse(id), From: "active", To: "limited"}
	var snooze *rivertype.JobSnoozeError
	if err := w.Work(t.Context(), &river.Job[userDelivery]{Args: a}); !errors.As(err, &snooze) {
		t.Errorf("chat retargeted: %v", err)
	}
}

func TestTrafficResetKeepsExactCounterInSignedWebhook(t *testing.T) {
	var received receivers
	server := httptest.NewServer(&received)
	defer server.Close()
	const secret = "reset-test-signing-key"
	w := deliveryWorker{hooks: webhook.New([]string{server.URL}, secret)}
	for _, previous := range []int64{0, 9007199254740993} {
		event := userDelivery{Event: trafficReset, Recipient: webhook.DestinationID(server.URL), UserID: uuid.Nil, PreviousUsedBytes: &previous}
		encoded, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		var job river.Job[userDelivery]
		if err = json.Unmarshal(encoded, &job.Args); err != nil {
			t.Fatal(err)
		}
		if err = w.Work(t.Context(), &job); err != nil {
			t.Fatal(err)
		}
		received.mu.Lock()
		call := received.all[len(received.all)-1]
		received.mu.Unlock()
		want := fmt.Sprintf(`{"event":"user.traffic-reset","timestamp":%s,"data":{"userId":"%s","previousUsedBytes":"%d"}}`, call.stamp, uuid.Nil, previous)
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = io.WriteString(mac, call.stamp+"."+want)
		if call.body != want || call.event != trafficReset || call.signature != hex.EncodeToString(mac.Sum(nil)) {
			t.Fatalf("incorrect signed reset webhook for counter %d", previous)
		}
	}
}

func TestWebhookSigningPolicyFromOldAndUnsignedJobs(t *testing.T) {
	signatures := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { signatures <- r.Header.Get("X-Iceslab-Signature") }))
	defer server.Close()
	w := deliveryWorker{hooks: webhook.New([]string{server.URL}, "")}
	a := userDelivery{Event: updated, Recipient: webhook.DestinationID(server.URL), UserID: uuid.Nil, Changes: []string{"username"}}
	var snooze *rivertype.JobSnoozeError
	if err := w.Work(t.Context(), &river.Job[userDelivery]{Args: a}); !errors.As(err, &snooze) {
		t.Fatalf("legacy signing policy without key: %v", err)
	}
	if len(signatures) != 0 {
		t.Fatal("legacy job sent without a key")
	}
	unsigned := false
	a.SignatureRequired = &unsigned
	if err := w.Work(t.Context(), &river.Job[userDelivery]{Args: a}); err != nil {
		t.Fatal(err)
	}
	if signature := <-signatures; signature != "" {
		t.Fatal("unexpected signature without a configured key")
	}
	a.SignatureRequired = nil
	w.hooks = webhook.New([]string{server.URL}, "restored")
	if err := w.Work(t.Context(), &river.Job[userDelivery]{Args: a}); err != nil {
		t.Fatal(err)
	}
	if signature := <-signatures; signature == "" {
		t.Fatal("unsigned legacy job after restoring key")
	}
}

func TestEmptyNotificationSettingsNeedNoQueue(t *testing.T) {
	q, err := NewQueue(nil, settings.Notifications{}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if err = q.EnqueueUserUpdate(t.Context(), nil, UserUpdate{UserID: uuid.Nil, Changes: []string{"status"}, From: "active", To: "expired"}); err != nil {
		t.Fatal(err)
	}
	q, err = NewQueue(nil, settings.Notifications{TelegramToken: "only", TelegramChat: "chat"}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		changes  []string
		from, to string
	}{{nil, "active", "active"}, {[]string{"username"}, "", ""}, {[]string{"status"}, "active", "disabled"}} {
		if err = q.EnqueueUserUpdate(t.Context(), nil, UserUpdate{UserID: uuid.Nil, Changes: tc.changes, From: tc.from, To: tc.to}); err != nil {
			t.Fatal(err)
		}
	}
}

type receipt struct{ path, event, body, stamp, signature string }
type receivers struct {
	mu       sync.Mutex
	all      []receipt
	failures int
}

func (s *receivers) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	c := receipt{r.URL.Path, r.Header.Get("X-Iceslab-Event"), string(body), r.Header.Get("X-Iceslab-Timestamp"), r.Header.Get("X-Iceslab-Signature")}
	s.mu.Lock()
	s.all = append(s.all, c)
	fail := c.path == "/a-private-path" && c.event == updated && s.failures < 2
	if fail {
		s.failures++
	}
	s.mu.Unlock()
	if fail {
		w.WriteHeader(500)
		_, _ = io.WriteString(w, "private-response-body")
		return
	}
	w.WriteHeader(204)
}

func TestRiverPersistsIndependentNotificationOutcomes(t *testing.T) {
	dsn := os.Getenv("NOTIFICATIONS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set NOTIFICATIONS_TEST_DATABASE_URL to a fresh loopback iceslab_notifications_test")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/iceslab_notifications_test" {
		t.Fatal("expected dedicated loopback notifications database")
	}
	ctx := t.Context()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open notification test database")
	}
	t.Cleanup(db.Close)
	var name string
	if err = db.QueryRow(ctx, "select current_database()").Scan(&name); err != nil || name != "iceslab_notifications_test" {
		t.Fatal("check notification test database")
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err = schema.UpMemberships(ctx, db, logger); err != nil {
		t.Fatal(err)
	}
	count := func() int {
		var n int
		if err := db.QueryRow(ctx, "select count(*) from panel.river_job").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count() != 0 {
		t.Fatal("expected a fresh database for the restart test")
	}
	var recorder receivers
	server := httptest.NewServer(&recorder)
	t.Cleanup(server.Close)
	a, b := server.URL+"/a-private-path", server.URL+"/b-private-path"
	old, next := server.URL+"/old-private-path", server.URL+"/new-private-path"
	cfg := settings.Notifications{WebhookURLs: []string{a, b, old}, WebhookSecret: "fixture-signing-key", TelegramToken: "fixture-bot-token", TelegramChat: "fixture-chat"}
	producer, err := NewQueue(db, cfg, logger)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.MustParse("1674b025-88a6-4e10-981d-7af1987dee05")
	changes := []string{"status", "expireAt", "groupIds"}
	edit := func(commit bool) {
		tx, err := db.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err = producer.EnqueueUserUpdate(ctx, tx, UserUpdate{UserID: id, Changes: changes, From: "active", To: "limited"}); err != nil {
			t.Fatal(err)
		}
		if commit {
			if err = tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	edit(false)
	if count() != 0 {
		t.Fatal("partial deliveries survived the edit rollback")
	}
	edit(true)
	if count() != 7 {
		t.Fatalf("expected six webhook deliveries and one chat message, got %d", count())
	}
	// Simulate a long operator outage. Signed HTTP timestamps must be issued
	// by the running worker and should remain acceptable to a replay window.
	if _, err = db.Exec(ctx, "update panel.river_job set created_at=created_at-interval '2 days'"); err != nil {
		t.Fatal(err)
	}
	// The active signing key may rotate while a job is waiting. The job records
	// the policy, never the old secret or a digest from which to guess it.
	originalSecret := cfg.WebhookSecret
	cfg.WebhookSecret = "rotated-fixture-key"
	partial := cfg
	partial.WebhookURLs = []string{b, next, a}
	partial.TelegramChat = "replacement-chat"
	start := func(workerSettings settings.Notifications) *river.Client[pgx.Tx] {
		t.Helper()
		w := &deliveryWorker{hooks: webhook.New(workerSettings.WebhookURLs, workerSettings.WebhookSecret), chatID: telegramID(workerSettings), chat: telegram.NewAt(server.URL, workerSettings.TelegramToken, workerSettings.TelegramChat, logger)}
		client, err := workerClient(db, logger, w)
		if err != nil {
			t.Fatal(err)
		}
		if err = client.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { stopNotificationTestWorker(t, client) })
		return client
	}
	startMS := time.Now().UnixMilli()
	missingKey := partial
	missingKey.WebhookURLs = cfg.WebhookURLs
	missingKey.WebhookSecret = ""
	unready := start(missingKey)
	awaitNotificationTest(t, func() bool {
		var allPending, signed, chat int
		err := db.QueryRow(ctx, `select
			count(*) filter (where state='scheduled' and attempt=0 and coalesce(cardinality(errors),0)=0),
			count(*) filter (where args->'signatureRequired'='true'::jsonb),
			count(*) filter (where args->>'recipient'=$1 and not (args ? 'signatureRequired'))
			from panel.river_job`, telegramID(cfg)).Scan(&allPending, &signed, &chat)
		if err != nil {
			t.Fatal(err)
		}
		return allPending == 7 && signed == 6 && chat == 1
	})
	stopNotificationTestWorker(t, unready)
	recorder.mu.Lock()
	callsWhileMissing := len(recorder.all)
	recorder.mu.Unlock()
	if callsWhileMissing != 0 {
		t.Fatal("worker without secret sent a queued message")
	}

	first := start(partial)
	awaitNotificationTest(t, func() bool {
		var attempts int
		if err := db.QueryRow(ctx, "select coalesce(cardinality(errors),0) from panel.river_job where args->>'recipient'=$1 and args->>'event'=$2", webhook.DestinationID(a), updated).Scan(&attempts); err != nil {
			t.Fatal(err)
		}
		return attempts > 0
	})
	awaitNotificationTest(t, func() bool {
		var pending int
		if err := db.QueryRow(ctx, "select count(*) from panel.river_job where state='scheduled' and attempt=0 and coalesce(cardinality(errors),0)=0 and args->>'recipient'=any($1::text[])", []string{webhook.DestinationID(old), telegramID(cfg)}).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		return pending == 3
	})
	stopNotificationTestWorker(t, first)
	recorder.mu.Lock()
	for _, sent := range recorder.all {
		if sent.path == "/old-private-path" || sent.path == "/new-private-path" || strings.HasPrefix(sent.path, "/bot") {
			t.Error("unavailable recipient was reassigned")
		}
	}
	recorder.mu.Unlock()
	// Restore the original chat and URL. Even with a different list order, the
	// next scheduled attempts must reach the intended receivers by themselves.
	cfg.WebhookURLs = []string{b, old, a}
	second := start(cfg)
	awaitNotificationTest(t, func() bool {
		var done int
		if err := db.QueryRow(ctx, "select count(*) from panel.river_job where state='completed'").Scan(&done); err != nil {
			t.Fatal(err)
		}
		return done == 7
	})
	stopNotificationTestWorker(t, second)
	var attempt, nErrors int
	if err = db.QueryRow(ctx, "select attempt,cardinality(errors) from panel.river_job where args->>'recipient'=$1 and args->>'event'=$2", webhook.DestinationID(a), updated).Scan(&attempt, &nErrors); err != nil || attempt != 3 || nErrors != 2 {
		t.Fatalf("want two failures and success on attempt 3: attempt=%d errors=%d err=%v", attempt, nErrors, err)
	}
	var stored string
	if err = db.QueryRow(ctx, "select string_agg(args::text || coalesce(errors::text,''),' ') from panel.river_job").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{server.URL, "private-path", "private-response-body", originalSecret, cfg.WebhookSecret, cfg.TelegramToken, cfg.TelegramChat} {
		if strings.Contains(stored, marker) {
			t.Fatal("private configuration or response stored in queue arguments or errors")
		}
	}
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	attempts := map[string]int{}
	timestamps := map[string]bool{}
	for _, c := range recorder.all {
		attempts[c.path+c.event]++
		if c.path == "/botfixture-bot-token/sendMessage" {
			var message struct {
				Chat string `json:"chat_id"`
			}
			if err := json.Unmarshal([]byte(c.body), &message); err != nil || message.Chat != cfg.TelegramChat {
				t.Error("wrong restored Telegram recipient")
			}
			continue
		}
		switch c.path {
		case "/a-private-path", "/b-private-path", "/old-private-path":
		default:
			t.Fatalf("delivery to unconfigured path %q", c.path)
		}
		stamp, err := strconv.ParseInt(c.stamp, 10, 64)
		if err != nil || stamp < startMS || stamp > time.Now().UnixMilli() {
			t.Fatal("stale signed timestamp")
		}
		data := fmt.Sprintf(`{"userId":"%s","changes":["status","expireAt","groupIds"]}`, id)
		if c.event == statusChanged {
			data = fmt.Sprintf(`{"userId":"%s","from":"active","to":"limited"}`, id)
		}
		want := fmt.Sprintf(`{"event":"%s","timestamp":%d,"data":%s}`, c.event, stamp, data)
		if c.body != want {
			t.Errorf("invalid wire data: %s", c.body)
		}
		mac := hmac.New(sha256.New, []byte(cfg.WebhookSecret))
		_, _ = io.WriteString(mac, c.stamp+"."+want)
		if c.signature != hex.EncodeToString(mac.Sum(nil)) {
			t.Fatal("signature did not match attempt timestamp and body")
		}
		if c.path == "/a-private-path" && c.event == updated {
			timestamps[c.stamp] = true
		}
	}
	if len(recorder.all) != 9 || attempts["/old-private-path"+updated] != 1 || attempts["/old-private-path"+statusChanged] != 1 || attempts["/botfixture-bot-token/sendMessage"] != 1 || attempts["/a-private-path"+updated] != 3 || attempts["/a-private-path"+statusChanged] != 1 || attempts["/b-private-path"+updated] != 1 || attempts["/b-private-path"+statusChanged] != 1 || len(timestamps) != 3 {
		t.Errorf("unexpected receiver counts %v or missing fresh signatures", attempts)
	}
}

func awaitNotificationTest(t *testing.T, predicate func() bool) {
	t.Helper()
	end := time.Now().Add(70 * time.Second)
	for !predicate() {
		if time.Now().After(end) {
			t.Fatal("timed out waiting for River delivery")
		}
		time.Sleep(30 * time.Millisecond)
	}
}

func stopNotificationTestWorker(t *testing.T, c *river.Client[pgx.Tx]) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.StopAndCancel(ctx); err != nil {
		t.Error(err)
	}
}
