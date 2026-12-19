//go:build linux

package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/mtproto"
)

// This exercises a real idle mtg process and a metrics outage, without Telegram traffic.
func TestStatsMTGPrometheus(t *testing.T) {
	bin := os.Getenv("ICESLAB_TEST_MTG_BIN")
	if bin == "" {
		t.Skip("requires pinned mtg in a network-isolated container")
	}
	requireIsolatedStatsNetwork(t)
	const user = "0c263734-8da9-4170-8aec-810c0b9b6bb1"
	port, metrics := statsTCPPort(t), statsTCPPort(t)
	for metrics == port {
		metrics = statsTCPPort(t)
	}
	var fail atomic.Bool
	var forwarded atomic.Int32
	client := &http.Client{Timeout: 2 * time.Second}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/metrics", metrics), nil)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		resp, err := client.Do(req)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil || resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte("# TYPE mtg_concurrency_limited counter")) {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		forwarded.Add(1)
		_, _ = w.Write(body)
	}))
	defer proxy.Close()
	const domain = "stats.test"
	a := mtproto.New(mtproto.Config{BinaryPath: bin, ConfigPath: filepath.Join(t.TempDir(), "mtg.toml"), MetricsURL: proxy.URL,
		Inbound: mtproto.InboundConfig{Domain: domain, Secret: mtproto.DeriveSecret(rand.Text(), domain), ListenPort: port, StatsPort: metrics}}, slog.New(slog.DiscardHandler))
	if err := a.Start(t.Context()); err != nil {
		t.Fatal("start mtg")
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := a.Stop(ctx); err != nil {
			t.Error("stop mtg")
		}
	}()
	if err := a.AddUser(core.User{UserID: user}); err != nil {
		t.Fatal("add synthetic roster entry")
	}
	waitStatsListener(t, metrics)
	waitStatsListener(t, port)
	srv := newServerWith(t, a)
	for i, outage := range []bool{false, true, false} {
		fail.Store(outage)
		resp := statsOf(t, srv)
		if !a.Healthy() || len(resp.Cores) != 1 {
			t.Fatal("expected one running mtg core")
		}
		c := resp.Cores[0]
		if c.Protocol != "mtproto" || c.Engine != "mtproto" || c.NoData != outage || c.BytesIn != 0 || c.BytesOut != 0 {
			t.Fatalf("incorrect core state at poll %d", i)
		}
		if outage {
			if len(resp.Users) != 0 {
				t.Fatal("missing metrics must not report users")
			}
			continue
		}
		if len(resp.Users) != 1 || resp.Users[0].UserID != user || resp.Users[0].BytesIn != 0 || resp.Users[0].BytesOut != 0 {
			t.Fatal("expected zero per-user MTProto traffic")
		}
	}
	if forwarded.Load() != 2 {
		t.Fatal("expected two successful native scrapes")
	}
}
