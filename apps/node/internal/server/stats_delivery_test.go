package server

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

// statsDeltaAdapter is deliberately a delta-producing adapter. The delivery
// protocol must persist the bytes returned by one read before acknowledging
// that batch; a repeated ACK must therefore not call GetStats again.
type statsDeltaAdapter struct {
	mu    sync.Mutex
	stats []core.Stats
	calls int
	name  string
}

func (a *statsDeltaAdapter) Name() string { return a.name }
func (a *statsDeltaAdapter) Engine() string {
	if a.name == "shadowsocks" {
		return "xray"
	}
	return a.name
}
func (a *statsDeltaAdapter) Start(context.Context) error             { return nil }
func (a *statsDeltaAdapter) Stop(context.Context) error              { return nil }
func (a *statsDeltaAdapter) Healthy() bool                           { return true }
func (a *statsDeltaAdapter) ApplyInbound(int, json.RawMessage) error { return nil }
func (a *statsDeltaAdapter) AddUser(core.User) error                 { return nil }
func (a *statsDeltaAdapter) RemoveUser(string) error                 { return nil }

func (a *statsDeltaAdapter) GetStats() (*core.Stats, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls++
	index := a.calls - 1
	if index >= len(a.stats) {
		return &core.Stats{}, nil
	}
	value := a.stats[index]
	return &value, nil
}

func (a *statsDeltaAdapter) callCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls
}

func statsDeliveryAdapter(values ...core.Stats) *statsDeltaAdapter {
	return &statsDeltaAdapter{name: "hysteria", stats: values}
}

func statsDeliveryRequest(t *testing.T, srv *Server, ack string) (int, http.Header, []byte) {
	t.Helper()
	status, headers, body, err := statsDeliveryRequestErr(srv, ack)
	if err != nil {
		t.Fatal(err)
	}
	return status, headers, body
}

func statsDeliveryRequestErr(srv *Server, ack string) (int, http.Header, []byte, error) {
	req := httptest.NewRequest(http.MethodGet, "/stats", nil)
	if ack != "" {
		req.Header.Set("X-Iceslab-Stats-Ack", ack)
	}
	rec := httptest.NewRecorder()
	srv.routes().ServeHTTP(rec, req)
	body, err := io.ReadAll(rec.Result().Body)
	if err != nil {
		return rec.Code, rec.Header(), nil, err
	}
	return rec.Code, rec.Header(), body, nil
}

func TestStatsDeliveryAckProtocol(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux journal")
	}
	first := core.Stats{Users: []core.UserStats{{UserID: "delta-user", BytesIn: 10, BytesOut: 20}}, TotalBytesIn: 10, TotalBytesOut: 20}
	second := core.Stats{Users: []core.UserStats{{UserID: "delta-user", BytesIn: 30, BytesOut: 40}}, TotalBytesIn: 30, TotalBytesOut: 40}
	adapter := statsDeliveryAdapter(first, second)
	server := newServerWith(t, adapter)
	server.cfg.InboundsStorePath = filepath.Join(t.TempDir(), "inbounds.json")

	status, headers, body := statsDeliveryRequest(t, server, "initial")
	if status != http.StatusOK {
		t.Fatalf("initial status: %d", status)
	}
	id1 := headers.Get("X-Iceslab-Stats-Id")
	if len(id1) != 32 || strings.ToLower(id1) != id1 || !isLowerHex(id1) {
		t.Fatalf("initial stats id is not lowercase hex: %q", id1)
	}
	if adapter.callCount() != 1 {
		t.Fatalf("initial GetStats calls: %d", adapter.callCount())
	}

	status, headers2, body2 := statsDeliveryRequest(t, server, "initial")
	if status != http.StatusOK || headers2.Get("X-Iceslab-Stats-Id") != id1 || string(body2) != string(body) {
		t.Fatal("same ACK did not replay the exact pending batch")
	}
	if adapter.callCount() != 1 {
		t.Fatalf("same ACK reread adapter: %d calls", adapter.callCount())
	}

	const concurrent = 8
	results := make(chan struct {
		status int
		id     string
		body   string
	}, concurrent)
	var wg sync.WaitGroup
	for range concurrent {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, headers, body, err := statsDeliveryRequestErr(server, "initial")
			if err != nil {
				results <- struct {
					status int
					id     string
					body   string
				}{http.StatusInternalServerError, "", err.Error()}
				return
			}
			results <- struct {
				status int
				id     string
				body   string
			}{status, headers.Get("X-Iceslab-Stats-Id"), string(body)}
		}()
	}
	wg.Wait()
	close(results)
	for result := range results {
		if result.status != http.StatusOK || result.id != id1 || result.body != string(body) {
			t.Fatalf("concurrent replay differed: %+v", result)
		}
	}
	if adapter.callCount() != 1 {
		t.Fatalf("concurrent same ACK reread adapter: %d calls", adapter.callCount())
	}

	// A fresh Server over the same store must replay the pending bytes without
	// asking the replacement adapter to read a new delta.
	restartedAdapter := statsDeliveryAdapter(second)
	restarted := newServerWith(t, restartedAdapter)
	restarted.cfg.InboundsStorePath = server.cfg.InboundsStorePath
	status, headers, restartedBody := statsDeliveryRequest(t, restarted, "initial")
	if status != http.StatusOK || headers.Get("X-Iceslab-Stats-Id") != id1 || string(restartedBody) != string(body) {
		t.Fatal("restart did not preserve pending stats batch")
	}
	if restartedAdapter.callCount() != 0 {
		t.Fatalf("restart reread pending stats: %d calls", restartedAdapter.callCount())
	}

	status, headers, bodyNext := statsDeliveryRequest(t, restarted, id1)
	if status != http.StatusOK {
		t.Fatalf("acknowledging first batch: %d", status)
	}
	id2 := headers.Get("X-Iceslab-Stats-Id")
	if len(id2) != 32 || !isLowerHex(id2) || id2 == id1 || string(bodyNext) == string(body) {
		t.Fatal("acknowledging first batch did not open a new delta batch")
	}
	if restartedAdapter.callCount() != 1 {
		t.Fatalf("new batch GetStats calls: %d", restartedAdapter.callCount())
	}

	// If the second response was lost the panel still acknowledges id1.
	status, headers, replay := statsDeliveryRequest(t, restarted, id1)
	if status != http.StatusOK || headers.Get("X-Iceslab-Stats-Id") != id2 || string(replay) != string(bodyNext) {
		t.Fatal("lost second response was not replayed")
	}
	// An earlier request must never advance the active batch.
	status, _, _ = statsDeliveryRequest(t, restarted, "initial")
	if status != http.StatusConflict {
		t.Fatalf("stale ACK status: %d", status)
	}
	if restartedAdapter.callCount() != 1 {
		t.Fatalf("stale ACK reread adapter: %d calls", restartedAdapter.callCount())
	}
	status, _, _ = statsDeliveryRequest(t, restarted, "not-an-ack")
	if status != http.StatusBadRequest {
		t.Fatalf("invalid ACK status: %d", status)
	}
	if restartedAdapter.callCount() != 1 {
		t.Fatalf("invalid ACK reread adapter: %d calls", restartedAdapter.callCount())
	}
}

func TestStatsWithoutAckKeepsLegacyResponse(t *testing.T) {
	adapter := statsDeliveryAdapter(core.Stats{Users: []core.UserStats{{UserID: "legacy-user", BytesIn: 1, BytesOut: 2}}})
	server := newServerWith(t, adapter)
	server.cfg.InboundsStorePath = filepath.Join(t.TempDir(), "inbounds.json")
	status, headers, body := statsDeliveryRequest(t, server, "")
	if status != http.StatusOK || headers.Get("X-Iceslab-Stats-Id") != "" || len(body) == 0 {
		t.Fatalf("legacy response changed: status=%d id=%q body=%d", status, headers.Get("X-Iceslab-Stats-Id"), len(body))
	}
	if adapter.callCount() != 1 {
		t.Fatalf("legacy response did not read adapter once: %d", adapter.callCount())
	}
}

func isLowerHex(value string) bool {
	if len(value) != 32 {
		return false
	}
	decoded, err := hex.DecodeString(value)
	return err == nil && hex.EncodeToString(decoded) == value
}

func confirmStatsForTest(server *Server, id string) int {
	r := httptest.NewRequest(http.MethodPost, "/stats", nil)
	r.Header.Set("X-Iceslab-Stats-Ack", id)
	w := httptest.NewRecorder()
	server.routes().ServeHTTP(w, r)
	return w.Code
}

func TestStatsStorageFailureAndConfirmation(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux journal")
	}
	a := statsDeliveryAdapter(core.Stats{TotalBytesIn: 10}, core.Stats{TotalBytesIn: 20})
	s := newServerWith(t, a)
	dir := filepath.Join(t.TempDir(), "missing")
	s.cfg.InboundsStorePath = filepath.Join(dir, "inbounds.json")
	if status, _, _ := statsDeliveryRequest(t, s, "initial"); status != 503 {
		t.Fatal("missing storage accepted")
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	status, h, _ := statsDeliveryRequest(t, s, "initial")
	id := h.Get("X-Iceslab-Stats-Id")
	if status != 200 || !isLowerHex(id) || a.callCount() != 1 {
		t.Fatal("lost the in-memory batch")
	}
	info, err := os.Stat(s.statsPath())
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("missing or exposed journal")
	}
	if status, _, _ := statsDeliveryRequest(t, s, ""); status != 409 {
		t.Fatal("legacy read disturbed pending stats")
	}
	if confirmStatsForTest(s, strings.Repeat("a", 32)) != 409 || confirmStatsForTest(s, id) != 204 || confirmStatsForTest(s, id) != 204 {
		t.Fatal("confirmation was not conditional and idempotent")
	}
	data, err := os.ReadFile(s.statsPath())
	var receipt statsBatch
	if err != nil || json.Unmarshal(data, &receipt) != nil || receipt.ID != id || string(receipt.Body) != "null" {
		t.Fatal("missing durable receipt or retained payload")
	}
	path := s.cfg.InboundsStorePath
	s = newServerWith(t, a)
	s.cfg.InboundsStorePath = path
	if status, _, _ := statsDeliveryRequest(t, s, ""); status != 409 || a.callCount() != 1 {
		t.Fatal("legacy client drained a confirmed stream")
	}
	if confirmStatsForTest(s, id) != 204 || confirmStatsForTest(s, strings.Repeat("e", 32)) != 409 {
		t.Fatal("restart discarded confirmation")
	}
	if status, _, _ := statsDeliveryRequest(t, s, "initial"); status != 409 || a.callCount() != 1 {
		t.Fatal("late request read a new delta")
	}
	if status, _, _ := statsDeliveryRequest(t, s, id); status != 200 || a.callCount() != 2 {
		t.Fatal("next observation unavailable")
	}
	if err := os.WriteFile(s.statsPath(), []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	restarted := newServerWith(t, a)
	restarted.cfg.InboundsStorePath = s.cfg.InboundsStorePath
	if status, _, _ := statsDeliveryRequest(t, restarted, id); status != 503 || a.callCount() != 2 {
		t.Fatal("corrupt journal advanced counters")
	}
}

func TestStatsWithoutStorageDoesNotPromiseReplay(t *testing.T) {
	a := statsDeliveryAdapter(core.Stats{TotalBytesIn: 10})
	s := newServerWith(t, a)
	status, h, _ := statsDeliveryRequest(t, s, "initial")
	if status != 200 || h.Get("X-Iceslab-Stats-Id") != "" {
		t.Fatal("unexpected durable observation")
	}
}

func TestStatsEmptyIntervalKeepsReceipt(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux journal")
	}
	a := statsDeliveryAdapter(core.Stats{TotalBytesIn: 10}, core.Stats{}, core.Stats{TotalBytesIn: 20})
	path := filepath.Join(t.TempDir(), "inbounds.json")
	start := func() *Server { s := newServerWith(t, a); s.cfg.InboundsStorePath = path; return s }
	s := start()
	_, h, _ := statsDeliveryRequest(t, s, "initial")
	first := h.Get("X-Iceslab-Stats-Id")
	status, h, body := statsDeliveryRequest(t, s, first)
	empty := h.Get("X-Iceslab-Stats-Id")
	if status != 200 || !isLowerHex(empty) || first == empty {
		t.Fatal("empty interval lost its receipt")
	}
	s = start()
	status, h, replay := statsDeliveryRequest(t, s, first)
	if status != 200 || h.Get("X-Iceslab-Stats-Id") != empty || string(body) != string(replay) || a.callCount() != 2 {
		t.Fatal("empty interval replay changed")
	}
	if confirmStatsForTest(s, empty) != 204 {
		t.Fatal("confirmation failed")
	}
	s = start()
	if status, _, _ := statsDeliveryRequest(t, s, first); status != 409 || a.callCount() != 2 {
		t.Fatal("stale ack drained a new interval")
	}
	if status, _, _ := statsDeliveryRequest(t, s, empty); status != 200 || a.callCount() != 3 {
		t.Fatal("next interval blocked")
	}
}

func TestStatsFirstEmptyInterval(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux journal")
	}
	for _, name := range []string{"hysteria", "shadowsocks", "amneziawg"} {
		a := statsDeliveryAdapter(core.Stats{}, core.Stats{TotalBytesIn: 10})
		a.name = name
		s := newServerWith(t, a)
		s.cfg.InboundsStorePath = filepath.Join(t.TempDir(), "inbounds.json")
		status, h, _ := statsDeliveryRequest(t, s, "initial")
		id := h.Get("X-Iceslab-Stats-Id")
		if status != 200 || !isLowerHex(id) || h.Get("X-Iceslab-Stats-Delivery") != "journal-v1" {
			t.Fatal("missing initial receipt", name)
		}
		if status, h, _ := statsDeliveryRequest(t, s, "initial"); status != 200 || h.Get("X-Iceslab-Stats-Id") != id || a.callCount() != 1 {
			t.Fatal("duplicate initial read", name)
		}
	}
}

func TestStatsJournalDistinguishesProtocolFromEngine(t *testing.T) {
	// Only the Xray-backed Shadowsocks adapter resets counters on read.
	for _, missing := range []bool{false, true} {
		sample := dto.GetStatsResponse{Cumulative: true, Cores: []dto.CoreTrafficTotal{
			{Protocol: "xray", Engine: "xray", Cumulative: true, NoData: missing},
			{Protocol: "shadowsocks", Engine: "singbox", Cumulative: true, NoData: missing},
		}}
		if requiresStatsJournal(sample) {
			t.Fatalf("cumulative adapters acquired a journal (missing=%t)", missing)
		}
		sample.Cores = append(sample.Cores, dto.CoreTrafficTotal{Protocol: "shadowsocks", Engine: "xray", NoData: missing})
		if !requiresStatsJournal(sample) {
			t.Fatalf("unprotected native Shadowsocks interval (missing=%t)", missing)
		}
	}
}
