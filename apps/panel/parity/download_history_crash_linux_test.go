//go:build linux

package parity_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/journal"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/mtls"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

// Only the journal route can fail. Snapshot and device checks still reach
// the same API stand, and every successful GET must deliver the full file.
func TestDownloadHistoryCrash(t *testing.T) {
	if os.Getenv("ICESLAB_M2_SUB_CHILD") == "1" {
		var cfg settings.Sub
		if json.NewDecoder(os.Stdin).Decode(&cfg) != nil || !strings.HasPrefix(cfg.Listen, "127.0.0.1:") || !strings.HasPrefix(cfg.SnapshotURL, "https://127.0.0.1:") {
			t.Fatal("invalid isolated sub")
		}
		if app.RunSub(t.Context(), cfg, "download-history", slog.New(slog.NewTextHandler(io.Discard, nil))) != nil {
			t.Fatal("sub stopped")
		}
		return
	}
	server, client := e4SubscriptionTLS(t)
	upstream := e4FreeAddress(t)
	tlsServer, err := mtls.Server(server.cert, server.key, server.ca)
	if err != nil {
		t.Fatal("server credentials")
	}
	tlsClient, err := mtls.Client(client.cert, client.key, client.ca)
	if err != nil {
		t.Fatal("client credentials")
	}
	origin, _ := url.Parse("https://" + upstream)
	proxy := httputil.NewSingleHostReverseProxy(origin)
	proxy.Transport = &http.Transport{TLSClientConfig: tlsClient}
	defer proxy.Transport.(*http.Transport).CloseIdleConnections()
	proxy.ErrorLog = log.New(io.Discard, "", 0)
	const (
		online  = 0
		offline = 1
		loseAck = 2
	)
	var mode, refused, committed, dbRejected atomic.Int32
	type delivery struct {
		Hash   [32]byte
		Stream string
		Last   int64
	}
	events := make(chan delivery, 32)
	proxy.ModifyResponse = func(res *http.Response) error {
		if res.Request.URL.Path == journal.Path && res.StatusCode == 503 {
			dbRejected.Add(1)
		}
		if res.Request.URL.Path != journal.Path || res.StatusCode != 200 {
			return nil
		}
		if mode.Load() == loseAck {
			committed.Add(1)
			return fmt.Errorf("withhold acknowledged journal response")
		}
		return nil
	}
	relay := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == journal.Path {
			raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			_ = r.Body.Close()
			var batch struct {
				Stream string
				Events []struct {
					Seq  int64
					Kind string
				}
			}
			if err != nil || json.Unmarshal(raw, &batch) != nil || len(batch.Events) == 0 || batch.Stream == "" {
				t.Error("invalid sender batch")
				w.WriteHeader(400)
				return
			}
			for _, e := range batch.Events {
				if e.Kind != "fetch" {
					t.Error("unexpected device event")
					w.WriteHeader(400)
					return
				}
			}
			select {
			case events <- delivery{sha256.Sum256(raw), batch.Stream, batch.Events[len(batch.Events)-1].Seq}:
			default:
				t.Error("unexpected journal retries")
			}
			if mode.Load() == offline {
				refused.Add(1)
				w.WriteHeader(503)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
		}
		proxy.ServeHTTP(w, r)
	}))
	relay.TLS = tlsServer
	relay.StartTLS()
	defer relay.Close()
	cfg := settings.Sub{Listen: e4FreeAddress(t), SnapshotURL: relay.URL + "/snapshot", CAFile: client.ca, CertFile: client.cert, KeyFile: client.key,
		RateLimitIP: 1000, RateLimitToken: 1000, JournalCapacity: 64, FetchJournalDir: t.TempDir(), PathPrefix: "/sub"}
	if os.Chmod(cfg.FetchJournalDir, 0700) != nil {
		t.Fatal("private history directory")
	}
	opts := &productAccessOperatorOptions{sub: cfg, snapshot: settings.SnapshotListener{Listen: upstream, CertFile: server.cert, KeyFile: server.key, ClientCAFile: server.ca}}
	withProductAccessOperatorOptions(t, opts, func(f productAccessOperator) {
		x := seedProductAccessFixture(t, f)
		f.exec("UPDATE nodes SET address='127.0.0.1' WHERE id=$1", x.node)
		f.exec("UPDATE hosts SET security_layer='none' WHERE binding_id=$1 OR binding_id=$2", x.bindingA, x.bindingB)
		await := func(stage string, ok func() bool) {
			t.Helper()
			for until := time.Now().Add(10 * time.Second); time.Now().Before(until) && f.ctx.Err() == nil; time.Sleep(30 * time.Millisecond) {
				if ok() {
					return
				}
			}
			t.Fatalf("timeout at %s", stage)
		}
		base := "http://" + cfg.Listen
		var lastRefused, lastWrites int
		health := func() (int, int) {
			resp, err := f.anon.Get(base + "/-/live")
			if err != nil {
				return -1, -1
			}
			defer resp.Body.Close()
			var live struct {
				FetchWrites        *int
				FetchWriteErrors   *int
				Users              int
				FetchPending       *int
				FetchRefused       *int
				FetchJournalFailed *bool
				JournalPending     int
			}
			if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&live) != nil {
				return -1, -1
			}
			if live.FetchPending == nil || live.FetchRefused == nil || live.FetchJournalFailed == nil || *live.FetchJournalFailed || live.JournalPending != 0 {
				t.Fatal("invalid durable history health")
			}
			if live.FetchWrites == nil || live.FetchWriteErrors == nil || *live.FetchWriteErrors != 0 {
				t.Fatal("incomplete HTTP writes")
			}
			lastWrites = *live.FetchWrites
			lastRefused = *live.FetchRefused
			return live.Users, *live.FetchPending
		}
		var proc *exec.Cmd
		kill := func() {
			t.Helper()
			if proc == nil {
				return
			}
			cmd := proc
			proc = nil
			if cmd.Process.Kill() != nil {
				t.Fatal("cannot kill child sub")
			}
			_ = cmd.Wait()
			if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || status.Signal() != syscall.SIGKILL {
				t.Fatal("sub did not exit by SIGKILL")
			}
			f.anon.CloseIdleConnections()
		}
		defer kill()
		start := func() {
			t.Helper()
			input, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal("encode test settings")
			}
			cmd := exec.CommandContext(f.ctx, os.Args[0], "-test.run=^TestDownloadHistoryCrash$", "-test.timeout=80s")
			cmd.Env = []string{"ICESLAB_M2_SUB_CHILD=1"}
			cmd.Stdin = bytes.NewReader(input)
			if cmd.Start() != nil {
				t.Fatal("launch isolated sub")
			}
			proc = cmd
			await("fresh snapshot", func() bool { users, _ := health(); return users == 2 })
		}
		next := func() delivery {
			t.Helper()
			select {
			case b := <-events:
				return b
			case <-time.After(6 * time.Second):
				t.Fatal("no journal POST")
			}
			return delivery{}
		}
		rows := func() int {
			t.Helper()
			var count int
			if f.pool.QueryRow(f.ctx, "SELECT count(*) FROM subscription_request_history WHERE user_id=$1", x.userA).Scan(&count) != nil {
				t.Fatal("read history")
			}
			return count
		}
		var first []byte
		files := 0
		fetch := func(method, path, agent string, want int) {
			t.Helper()
			req, _ := http.NewRequestWithContext(f.ctx, method, base+path, nil)
			req.Header.Set("User-Agent", agent)
			if path == "/sub/product-access-token-a" {
				req.Header.Set("Accept", "text/html")
			}
			res, err := f.anon.Do(req)
			if err != nil {
				t.Fatal("download failed")
			}
			defer res.Body.Close()
			b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
			if err != nil || res.StatusCode != want || len(b) >= 1<<20 {
				t.Fatalf("unexpected HTTP status=%d want=%d", res.StatusCode, want)
			}
			if method == "HEAD" && len(b) != 0 {
				t.Fatal("HEAD returned file")
			}
			if method == "GET" && want == 200 && strings.HasSuffix(path, "/raw") {
				if !bytes.Contains(b, []byte("vless://"+x.userA.String()+"@")) || !bytes.Contains(b, []byte(":444")) || (files != 0 && !bytes.Equal(first, b)) {
					t.Fatal("incomplete or different file")
				}
				first = b
				files++
			} else if bytes.Contains(b, []byte("vless://")) && want != 200 {
				t.Fatal("file served on refusal")
			}
		}
		const path = "/sub/product-access-token-a/raw"
		start()
		fetch("GET", path, "M2-first", 200)
		control := next()
		await("first receipt", func() bool { _, n := health(); return n == 0 && rows() == 1 })
		// Exercise a database transaction rollback while the API and all
		// unrelated tables remain available on the disposable stand.
		f.exec("ALTER TABLE subscription_request_history ADD CONSTRAINT m2_test_refuse CHECK (user_agent IS DISTINCT FROM 'M2-second') NOT VALID")
		defer f.exec("ALTER TABLE subscription_request_history DROP CONSTRAINT IF EXISTS m2_test_refuse")
		fetch("GET", path, "M2-second", 200)
		pending := next()
		if control.Stream != pending.Stream || control.Last != 1 || pending.Last != 2 {
			t.Fatal("unstable first stream")
		}
		await("uncommitted tail", func() bool {
			_, n := health()
			return dbRejected.Load() > 0 && n == 1 && rows() == 1 && lastWrites == 2
		})
		kill()
		f.exec("ALTER TABLE subscription_request_history DROP CONSTRAINT m2_test_refuse")
		mode.Store(loseAck)
		start()
		await("lost ACK after restart", func() bool { return committed.Load() > 0 && rows() == 2 })
		if next() != pending {
			t.Fatal("restart changed pending batch")
		}
		kill()
		mode.Store(online)
		start()
		if next() != pending {
			t.Fatal("lost ACK changed pending batch")
		}
		await("deduplicated replay", func() bool { _, n := health(); return n == 0 && rows() == 2 && lastWrites == 0 })
		t.Log("M2 recovered two downloads after two kills without duplicate")
		fetch("HEAD", path, "M2-head", 200)
		fetch("GET", "/sub/product-access-token-a", "M2-page", 200)
		fetch("GET", "/sub/missing-test-user/raw", "M2-missing", 404)
		mode.Store(offline)
		begin := time.Now()
		for i := 0; i < 64; i++ {
			fetch("GET", path, fmt.Sprintf("M2-burst-%02d", i), 200)
		}
		fetch("GET", path, "M2-overflow", 503)
		await("capacity", func() bool {
			_, n := health()
			return n == 64 && lastRefused == 1 && refused.Load() >= 1 && rows() == 2
		})
		mode.Store(online)
		await("flush", func() bool {
			_, n := health()
			return n == 0 && lastRefused == 1 && lastWrites == 64 && rows() == files
		})
		flushMs := time.Since(begin).Milliseconds()
		var good bool
		if err := f.pool.QueryRow(f.ctx, `SELECT count(*)=66 AND count(distinct user_agent)=66 AND
   bool_and(format='raw' AND (user_agent IN ('M2-first','M2-second') OR user_agent ~ '^M2-burst-([0-5][0-9]|6[0-3])$'))
   FROM subscription_request_history WHERE user_id=$1`, x.userA).Scan(&good); err != nil || !good || files != 66 {
			t.Fatal("download history mismatch")
		}
		if err := f.pool.QueryRow(f.ctx, `SELECT count(*)=1 AND bool_and(stream_id=$1::uuid AND last_sequence=66 AND skipped_sequences=0) FROM panel.subscription_journal_streams`, control.Stream).Scan(&good); err != nil || !good {
			t.Fatal("stream gap or changed identity")
		}
		if names, err := os.ReadDir(cfg.FetchJournalDir); err != nil || len(names) != 0 {
			t.Fatal("unconfirmed events after receipt")
		}
		f.login(t)
		status, list := f.request(t, true, "GET", "/api/dashboard/subscription-requests?days=1&limit=100", nil, f.origin)
		entries := mapObjects(list, "rows")
		if status != 200 || mapInt64(list, "total") != 66 || mapInt64(list, "users") != 1 || len(entries) != 66 {
			t.Fatalf("history report status=%d rows=%d", status, len(entries))
		}
		seen := map[string]bool{}
		for _, entry := range entries {
			agent := mapString(entry, "userAgent")
			if seen[agent] || !strings.HasPrefix(agent, "M2-") || mapString(entry, "username") != "product-access-a" || mapString(entry, "format") != "raw" {
				t.Fatal("wrong history entry")
			}
			seen[agent] = true
		}
		status, summary := f.request(t, true, "GET", "/api/dashboard/insights?days=1", nil, f.origin)
		requests, _ := summary["subRequests"].(map[string]any)
		if status != 200 || mapInt64(requests, "total") != 66 || mapInt64(requests, "uniqueUsers") != 1 {
			t.Fatalf("wrong insights status=%d", status)
		}
		checkDownloadReset(t, f, x, await, kill, start)
		t.Logf("M2 files=69 writes=69 reset=1 uncertain=1 pending=64 overflow=503 history=69 dashboard=69 burstToFlushMs=%d", flushMs)
	})
}
