package contract

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestPollHTTPFacts(t *testing.T) {
	pki := newTransportTestPKI(t)
	s := `{"users":[{"userId":"qa","bytesIn":9007199254740993,"bytesOut":2,"cumulative":false},{"userId":"legacy","bytesIn":1,"bytesOut":2}],"uptime":1,"totalBytesIn":10,"totalBytesOut":2,"cumulative":true,"cores":[{"engine":"xray","protocol":"xray","noData":true}],"lingering":[]}`
	h := `{"status":"ok","cores":[],"geoRestorePending":true,"chain":{"running":false,"error":"not ready","reservedPorts":[]}}`
	addr := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
		payload := h
		if r.URL.Path == "/stats" {
			payload = s
		}
		_, _ = io.WriteString(w, payload)
	})
	tr, db := pki.transport(t, addr)
	n := db.id
	ctx := t.Context()
	health, e := tr.PollHealth(ctx, n)
	if e != nil || !health.GeoRestorePending || health.State(false) != "online" || health.State(true) != "degraded" || *health.message(true) != "chain-process: not ready" {
		t.Fatalf("health %v", e)
	}
	stats, e := tr.PollStats(ctx, n)
	if e != nil || len(stats.Users) != 2 || stats.Users[0].BytesIn != 9007199254740993 || stats.Users[0].Cumulative == nil || *stats.Users[0].Cumulative || stats.Users[1].Cumulative != nil || stats.Lingering == nil || !stats.Cores[0].NoData {
		t.Fatalf("stats %v", e)
	}
	s = `{"users":[{"userId":"fault","bytesIn":-7}]}`
	if _, e = tr.PollStats(ctx, n); !errors.Is(e, ErrAgentUnconfirmed) {
		t.Fatal("negative counter accepted")
	}
	h = `{"status":"ok"}`
	if _, e = tr.PollHealth(ctx, n); !errors.Is(e, ErrAgentUnconfirmed) {
		t.Fatal("incomplete health accepted")
	}
	ctx2, cancel := context.WithTimeout(ctx, time.Millisecond)
	defer cancel()
	slow := pki.serve(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	other, db2 := pki.transport(t, slow)
	if _, e = other.PollHealth(ctx2, db2.id); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatalf("deadline: %v", e)
	}
}

func TestRestartIncreasedBaselineGrowthRepeatAndRollback(t *testing.T) {
	h := PollHealth{Cores: []PollAdapter{{Name: "xray", Restarts: &PollRestarts{Crash: 5, Memory: 4}}}}

	// The first observation establishes a baseline and must not notify.
	n := PollNode{}
	if _, _, ok := n.RestartIncreased(h); ok {
		t.Fatal("baseline reported as a restart")
	}

	// A failed transaction leaves the old snapshot untouched, so a retry still
	// observes the same increase. The caller updates oldRestarts only after CAS.
	n.oldRestarts = document(PollRestarts{Core: "xray", Total: 8})
	if core, total, ok := n.RestartIncreased(h); !ok || core != "xray" || total != 9 {
		t.Fatalf("growth = %q/%d/%v", core, total, ok)
	}
	if core, total, ok := n.RestartIncreased(h); !ok || core != "xray" || total != 9 {
		t.Fatalf("rollback retry = %q/%d/%v", core, total, ok)
	}

	// After a successful CAS the stored observation advances, so repeating the
	// same health response is not a second notification.
	n.oldRestarts = document(PollRestarts{Core: "xray", Total: 9})
	if _, _, ok := n.RestartIncreased(h); ok {
		t.Fatal("unchanged restart tally reported")
	}
}

func TestPollHealthCommit(t *testing.T) {
	ctx := t.Context()
	c := coreGateConn(t)
	if _, e := c.Exec(ctx, "CREATE TEMP TABLE nodes (LIKE public.nodes INCLUDING ALL)"); e != nil {
		t.Fatal(e)
	}
	id := uuid.New()
	if _, e := c.Exec(ctx, `INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,'qa','127.0.0.1','unknown',decode('00','hex'),now())`, id); e != nil {
		t.Fatal(e)
	}
	node := func() PollNode {
		t.Helper()
		r, e := NewNodes(c).PollNodes(ctx)
		if e != nil || len(r) != 1 {
			t.Fatalf("list %v", e)
		}
		return r[0]
	}
	save := func(n PollNode, h *PollHealth, fail error, commit bool) bool {
		t.Helper()
		tx, e := c.Begin(ctx)
		if e != nil {
			t.Fatal(e)
		}
		defer tx.Rollback(ctx)
		ok, e := RecordPollHealth(ctx, tx, n, h, fail, time.Now().UTC())
		if e != nil {
			t.Fatal(e)
		}
		if commit {
			if e = tx.Commit(ctx); e != nil {
				t.Fatal(e)
			}
		}
		return ok
	}
	h := PollHealth{}
	if e := json.Unmarshal([]byte(`{"status":"degraded","cores":[{"name":"xray","engine":"xray","running":false,"version":"26.3.27","restarts":{"memory":1,"crash":5,"total":8}}],"declaredEngines":["singbox"],"chain":{"running":false,"reservedPorts":[]}}`), &h); e != nil {
		t.Fatal(e)
	}
	n := node()
	if !save(n, &h, nil, false) || node().Status != "unknown" {
		t.Fatal("rollback")
	}
	if !save(n, &h, nil, true) || save(n, nil, ErrAgentUnconfirmed, true) {
		t.Fatal("stale response")
	}
	n = node()
	if n.Status != "degraded" || n.protocol != "singbox" || !n.singbox || n.coreVersion == nil || *n.coreVersion != "26.3.27" {
		t.Fatal("projection did not advance")
	}
	var msg string
	var count int
	if e := c.QueryRow(ctx, "SELECT last_status_message,(core_restarts->>'total')::int FROM nodes").Scan(&msg, &count); e != nil || msg != "not running: xray" || count != 6 {
		t.Fatal("message and restarts", e)
	}
	if !save(n, nil, ErrAgentUnconfirmed, true) {
		t.Fatal("transport failure")
	}
	n = node()
	if n.Status != "unreachable" || len(n.oldCores) == 0 || len(n.oldChain) == 0 {
		t.Fatal("failed RPC lost previous facts")
	}
	h.Status = "ok"
	h.Chain = nil
	if !save(n, &h, nil, true) {
		t.Fatal("recovery")
	}
	n = node()
	if n.Status != "online" || len(n.oldChain) != 0 {
		t.Fatal("missing chain on reachable agent was not cleared")
	}
	if _, e := c.Exec(ctx, "UPDATE nodes SET status='disabled' WHERE id=$1", id); e != nil {
		t.Fatal(e)
	}
	if save(n, &h, nil, true) {
		t.Fatal("overwrote disable")
	}
	ns, e := NewNodes(c).PollNodes(ctx)
	if e != nil || len(ns) != 0 {
		t.Fatal("scheduled disabled")
	}
}

type synthPollFixture struct {
	p  transportTestPKI
	tr *UserTransport
	db *userTransportDB
}

func startSynthPollAgent(t *testing.T, delta bool) synthPollFixture {
	t.Helper()
	bin := os.Getenv("SYNTH_AGENT")
	if bin == "" {
		t.Skip("requires the synth-agent test binary")
	}
	ctx := t.Context()
	p := newTransportTestPKI(t)
	pin := sha256.Sum256(p.panel.cert.Raw)
	in := map[string]string{"nodeCertPem": p.agent.certPEM, "nodeKeyPem": p.agent.keyPEM, "caCertPem": p.ca.certPEM, "panelClientFingerprint": hex.EncodeToString(pin[:])}
	payload, e := json.Marshal(in)
	if e != nil {
		t.Fatal(e)
	}
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	path := filepath.Join(t.TempDir(), "test-fleet.json")
	fleet, e := json.Marshal([]map[string]any{{"name": "test-node", "port": port, "payload": base64.RawURLEncoding.EncodeToString(payload)}})
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(path, fleet, 0600); e != nil {
		t.Fatal(e)
	}
	args := []string{"-nodes", path, "-host", "127.0.0.1", "-bytes-per-poll", "1000", "-online", "1"}
	if delta {
		args = append(args, "-delta-stats")
	}
	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(), "TMPDIR="+t.TempDir())
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	addr := net.JoinHostPort("localhost", strconv.Itoa(port))
	tr, db := p.transport(t, addr)
	deadline := time.Now().Add(15 * time.Second)
	for {
		h, err := tr.PollHealth(ctx, db.id)
		if err == nil {
			if h.State(false) != "online" || len(h.Cores) != 1 {
				t.Fatal("unexpected synth inventory")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("synth health failed", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	return synthPollFixture{p: p, tr: tr, db: db}
}

func TestPollSynthAgent(t *testing.T) {
	fixture := startSynthPollAgent(t, false)
	p, tr, db := fixture.p, fixture.tr, fixture.db
	ctx := t.Context()
	id := uuid.NewString()
	metrics, err := tr.PollMetrics(ctx, db.id)
	if err != nil || !metrics.valid() {
		t.Fatalf("synth host metrics: %v", err)
	}
	// The legacy bulk endpoint on this agent uses every adapter for an unscoped user.
	if err = tr.AddInboundRoster(ctx, db.id, []wire.AddUserRequest{{UserID: id, Username: "poll-fixture"}}, nil); err != nil {
		t.Fatal("synth roster", err)
	}
	for i := int64(1); i <= 2; i++ {
		s, err := tr.PollStats(ctx, db.id)
		if err != nil || len(s.Users) != 1 {
			t.Fatalf("synth stats %d, rows %d: %v", i, len(s.Users), err)
		}
		u := s.Users[0]
		if u.UserID != id || u.BytesIn != i*100 || u.BytesOut != i*900 || u.Cumulative == nil || !*u.Cumulative || u.Engine != "xray" {
			t.Fatalf("wrong synth counters for poll %d", i)
		}
	}
	wrong := transportCert(t, &p.ca, x509.ExtKeyUsageClientAuth)
	db.target.PanelClientCertPem = &wrong.certPEM
	db.target.PanelClientKeyPem = &wrong.keyPEM
	if _, err = tr.PollStats(ctx, db.id); err == nil {
		t.Fatal("synth accepted wrong client pin")
	}
}

func TestPollSynthAgentDelta(t *testing.T) {
	fixture := startSynthPollAgent(t, true)
	tr, db := fixture.tr, fixture.db
	id := uuid.NewString()
	if err := tr.AddInboundRoster(t.Context(), db.id, []wire.AddUserRequest{{UserID: id, Username: "poll-delta-fixture"}}, nil); err != nil {
		t.Fatal("synth roster", err)
	}

	first, firstID, err := tr.PollStatsAfter(t.Context(), db.id, nil)
	if err != nil || firstID == uuid.Nil || first.Cumulative || len(first.Users) != 1 {
		t.Fatalf("first delta stats: id=%s cumulative=%t users=%d err=%v", firstID, first.Cumulative, len(first.Users), err)
	}
	if got := first.Users[0]; got.UserID != id || got.BytesIn != 100 || got.BytesOut != 900 || got.Cumulative == nil || *got.Cumulative {
		t.Fatalf("first delta counters: %+v", got)
	}

	repeat, repeatID, err := tr.PollStatsAfter(t.Context(), db.id, nil)
	if err != nil || repeatID != firstID || !reflect.DeepEqual(repeat, first) {
		t.Fatalf("unconfirmed delta was not replayed: id=%s/%s stats=%+v/%+v err=%v", firstID, repeatID, first.Users, repeat.Users, err)
	}

	second, secondID, err := tr.PollStatsAfter(t.Context(), db.id, &firstID)
	if err != nil || secondID == uuid.Nil || secondID == firstID || len(second.Users) != 1 {
		t.Fatalf("second delta stats: id=%s cumulative=%t users=%d err=%v", secondID, second.Cumulative, len(second.Users), err)
	}
	if got := second.Users[0]; got.UserID != id || got.BytesIn != 100 || got.BytesOut != 900 || second.Cumulative {
		t.Fatalf("second delta counters: %+v cumulative=%t", got, second.Cumulative)
	}
	if err := tr.ConfirmStats(t.Context(), db.id, secondID); err != nil {
		t.Fatalf("confirm second delta: %v", err)
	}

	third, thirdID, err := tr.PollStatsAfter(t.Context(), db.id, &secondID)
	if err != nil || thirdID == uuid.Nil || thirdID == secondID || len(third.Users) != 1 {
		t.Fatalf("third delta stats: id=%s users=%d err=%v", thirdID, len(third.Users), err)
	}
	if got := third.Users[0]; got.UserID != id || got.BytesIn != 100 || got.BytesOut != 900 || third.Cumulative {
		t.Fatalf("third delta counters: %+v cumulative=%t", got, third.Cumulative)
	}
}

func TestPollRejectsIncompleteBaseline(t *testing.T) {
	const valid = `{"users":[{"userId":"q","bytesIn":3,"bytesOut":5}],"uptime":1,"totalBytesIn":3,"totalBytesOut":5}`
	cases := []string{
		strings.Replace(valid, `"bytesIn":3,`, "", 1),
		strings.Replace(valid, `"bytesOut":5`, `"bytesOut":null`, 1),
		strings.Replace(valid, `"bytesOut":5`, `"bytesOut":9223372036854775808`, 1),
		strings.Replace(valid, `"totalBytesIn":3,`, "", 1),
		strings.Replace(valid, `"uptime":1`, `"uptime":-1`, 1),
		valid[:len(valid)-1] + `,"cores":[{"protocol":"xray","engine":"xray","bytesOut":4}]}`,
	}
	for i, data := range cases {
		var w pollStatsWire
		if e := json.Unmarshal([]byte(data), &w); e == nil {
			if _, e = w.stats(); e == nil {
				t.Fatalf("case %d accepted", i)
			}
		}
	}
	var w pollStatsWire
	if e := json.Unmarshal([]byte(valid), &w); e != nil {
		t.Fatal(e)
	}
	s, e := w.stats()
	if e != nil || s.Users[0].Cumulative != nil || s.Lingering != nil {
		t.Fatal("legacy response refused", e)
	}
}
func TestPollStatsDoesNotReplayDrainedRead(t *testing.T) {
	p := newTransportTestPKI(t)
	var mu sync.Mutex
	var addrs []string
	address := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		addrs = append(addrs, r.RemoteAddr)
		n := len(addrs)
		mu.Unlock()
		if n == 2 {
			c, _, e := w.(http.Hijacker).Hijack()
			if e != nil {
				t.Error(e)
			} else {
				_ = c.Close()
			}
			return
		}
		_, _ = io.WriteString(w, `{"users":[],"uptime":1,"totalBytesIn":0,"totalBytesOut":0}`)
	})
	tr, db := p.transport(t, address)
	if _, e := tr.PollStats(t.Context(), db.id); e != nil {
		t.Fatal(e)
	}
	if _, e := tr.PollStats(t.Context(), db.id); e == nil {
		t.Fatal("drained read was retried")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(addrs) != 2 || addrs[0] == addrs[1] {
		t.Fatal("expected two independent single-attempt connections")
	}
}

func TestPollResponseBudget(t *testing.T) {
	if !withinPollBudget([]byte(`{"label":"quoted \" [,","a":[1,{"b":[1,2]}]}`), 4) {
		t.Fatal("escaped punctuation changed array count")
	}
	if withinPollBudget([]byte(`{"a":[null,null,null,null,null]}`), 4) {
		t.Fatal("tiny values exceeded response budget")
	}
	if withinPollBudget([]byte(strings.Repeat("[", 129)+strings.Repeat("]", 129)), 10000) {
		t.Fatal("excessive nesting")
	}
}

func TestPollStatsObservationHeader(t *testing.T) {
	previous := uuid.New()
	ack := hex.EncodeToString(previous[:])
	good := strings.Repeat("b", 32)
	for _, tc := range []struct {
		name   string
		values []string
		want   string
	}{
		{"legacy", nil, ""},
		{"valid", []string{good}, good},
		{"empty", []string{""}, "reject"},
		{"zero", []string{strings.Repeat("0", 32)}, "reject"},
		{"upper", []string{strings.ToUpper(good)}, "reject"},
		{"short", []string{"abcd"}, "reject"},
		{"invalid", []string{strings.Repeat("z", 32)}, "reject"},
		{"echo", []string{ack}, "reject"},
		{"duplicate", []string{good, good}, "reject"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newTransportTestPKI(t)
			address := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/stats" || r.Header.Get("X-Iceslab-Stats-Ack") != ack {
					t.Error("missing committed receipt")
				}
				for _, value := range tc.values {
					w.Header().Add("X-Iceslab-Stats-Id", value)
				}
				_, _ = io.WriteString(w, `{"users":[],"uptime":1,"totalBytesIn":0,"totalBytesOut":0}`)
			})
			tr, db := p.transport(t, address)
			defer tr.CloseIdleConnections()
			_, id, err := tr.PollStatsAfter(t.Context(), db.id, &previous)
			if tc.want == "reject" {
				if !errors.Is(err, ErrAgentUnconfirmed) || id != uuid.Nil {
					t.Fatalf("invalid observation accepted: %v", err)
				}
				return
			}
			if err != nil || (tc.want == "" && id != uuid.Nil) || (tc.want != "" && hex.EncodeToString(id[:]) != tc.want) {
				t.Fatalf("unexpected observation: %v", err)
			}
		})
	}
}

func TestPollStatsMixedVersions(t *testing.T) {
	for _, version := range []string{"", "journal-v1", "unsupported"} {
		p := newTransportTestPKI(t)
		address := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
			if version != "" {
				w.Header().Set("X-Iceslab-Stats-Delivery", version)
			}
			_, _ = io.WriteString(w, `{"users":[],"uptime":1,"totalBytesIn":120,"totalBytesOut":0,"cores":[{"protocol":"hysteria","engine":"hysteria","bytesIn":120,"bytesOut":0,"cumulative":false}]}`)
		})
		tr, db := p.transport(t, address)
		stats, id, err := tr.PollStatsAfter(t.Context(), db.id, nil)
		tr.CloseIdleConnections()
		if version == "" {
			if err != nil || id != uuid.Nil || stats.TotalBytesIn != 120 {
				t.Fatal("legacy sample lost or incorrectly marked replayable", err)
			}
		} else if !errors.Is(err, ErrAgentUnconfirmed) || id != uuid.Nil {
			t.Fatal("missing journal receipt accepted")
		}
	}
}
