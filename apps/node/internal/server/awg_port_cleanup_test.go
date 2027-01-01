package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/awgports"
)

func TestAWGPortPermitMTLS(t *testing.T) {
	pld, tlsConfig := shutdownTLS(t)
	q := portPermitQuery{uuid.New(), uuid.New(), uuid.New(), uuid.New(), strings.Repeat("a", 64), strings.Repeat("b", 64), uuid.New()}
	pld.NodeID = q.Node.String()
	cfg := Config{Payload: pld, Logger: slog.New(slog.DiscardHandler)}
	raw, _ := json.Marshal(q)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: tlsConfig, DisableKeepAlives: true}, Timeout: 3 * time.Second}
	defer client.CloseIdleConnections()
	post := func(url string, b []byte, want int) {
		t.Helper()
		resp, err := client.Post(url, "application/json", bytes.NewReader(b))
		if err != nil {
			t.Fatal("permit transport")
		}
		data, err := io.ReadAll(resp.Body)
		if resp.Body.Close() != nil || err != nil || resp.StatusCode != want {
			t.Fatalf("permit status %d want %d", resp.StatusCode, want)
		}
		sum := sha256.Sum256(b)
		expected, _ := json.Marshal(portPermitReply{true, hex.EncodeToString(sum[:])})
		if want == 200 && !bytes.Equal(data, expected) || want != 200 && bytes.Contains(data, []byte("permitted")) {
			t.Fatal("invalid permit response")
		}
	}
	post(startAWGDevicesTestServer(t, cfg)+portPermitPath, raw, 404)
	var calls atomic.Int64
	cfg.AWGPortPermit = func(_ context.Context, i, r, g uuid.UUID, s, h [32]byte) error {
		if i != q.Installation || r != q.Reservation || g != q.Generation || hex.EncodeToString(s[:]) != q.Scope || hex.EncodeToString(h[:]) != q.Intent || calls.Add(1) != 1 {
			return context.Canceled
		}
		return nil
	}
	pin := pld.PanelClientFingerprint
	pld.PanelClientFingerprint = strings.Repeat("a", 64)
	wrong := startAWGDevicesTestServer(t, cfg)
	if resp, err := client.Post(wrong+portPermitPath, "application/json", bytes.NewReader(raw)); err == nil {
		resp.Body.Close()
		t.Fatal("foreign pin accepted")
	} else if !strings.Contains(err.Error(), "remote error: tls:") {
		t.Fatal("expected TLS refusal")
	}
	pld.PanelClientFingerprint = pin
	base := startAWGDevicesTestServer(t, cfg)
	post(base+portCleanupPath, raw, 404)
	post(base+portPermitPath+"?x", raw, 400)
	post(base+portPermitPath, append(bytes.Clone(raw), ' '), 400)
	post(base+portPermitPath, bytes.Replace(raw, []byte("intent"), []byte("unknown"), 1), 400)
	if calls.Load() != 0 {
		t.Fatal("unexpected local lookup")
	}
	post(base+portPermitPath, raw, 200)
	post(base+portPermitPath, raw, 409)
	if calls.Load() != 2 {
		t.Fatal("cached permit")
	}
}

func TestAWGPortCleanupMTLS(t *testing.T) {
	pld, tlsConfig := shutdownTLS(t)
	cfg := Config{Payload: pld, Logger: slog.New(slog.DiscardHandler)}
	e := awgports.CleanupEvidence{Node: uuid.New(), Installation: uuid.New(), Generation: uuid.New(), Reservation: uuid.New(), Attempt: uuid.New(), Intent: [32]byte{1}, Scope: [32]byte{2}}
	e.Record = sha256.Sum256(append(e.Intent[:], e.Attempt[:]...))
	q := portCleanupQuery{e.Installation, e.Node, e.Generation, e.Reservation, 3, hex.EncodeToString(e.Scope[:]), uuid.New()}
	encode := func(cmd portCleanupQuery) string { data, _ := json.Marshal(cmd); return string(data) }
	raw := encode(q)
	transport := &http.Transport{TLSClientConfig: tlsConfig, DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	var reads atomic.Int64
	var corrupt atomic.Bool
	request := func(base, path, body string, status int) {
		t.Helper()
		resp, err := client.Post(base+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal("port check transport")
		}
		b, err := io.ReadAll(resp.Body)
		if resp.Body.Close() != nil || err != nil || resp.StatusCode != status {
			t.Fatalf("port check status %d want %d", resp.StatusCode, status)
		}
		if status != 200 {
			if bytes.Contains(b, []byte(e.Attempt.String())) {
				t.Fatal("leaked cleanup evidence")
			}
			return
		}
		var ack portCleanupReply
		sum := sha256.Sum256([]byte(body))
		if json.Unmarshal(b, &ack) != nil || !ack.OK || ack.Attempt != e.Attempt || ack.Digest != hex.EncodeToString(sum[:]) || ack.Record != hex.EncodeToString(e.Record[:]) || ack.Intent != hex.EncodeToString(e.Intent[:]) {
			t.Fatal("unexpected port ACK")
		}
	}
	pld.NodeID = e.Node.String()
	request(startAWGDevicesTestServer(t, cfg), portCleanupPath, raw, 404)
	cfg.AWGPortCleanup = func(_ context.Context, _, _ uuid.UUID) (awgports.CleanupEvidence, error) {
		reads.Add(1)
		a := e
		if corrupt.Load() {
			a.Record[0] ^= 1
		}
		return a, nil
	}
	pin := pld.PanelClientFingerprint
	pld.PanelClientFingerprint = ""
	if _, err := New(cfg); err == nil {
		t.Fatal("missing panel pin accepted")
	}
	pld.PanelClientFingerprint = strings.Repeat("a", 64)
	// The listener verifies the pin during TLS, before HTTP routing.
	wrong := startAWGDevicesTestServer(t, cfg)
	if resp, err := client.Post(wrong+portCleanupPath, "application/json", strings.NewReader(raw)); err == nil {
		_ = resp.Body.Close()
		t.Fatal("untrusted panel reached HTTP")
	} else if !strings.Contains(err.Error(), "remote error: tls:") {
		t.Fatalf("expected a remote TLS alert, got %T", err)
	}
	pld.PanelClientFingerprint = pin
	base := startAWGDevicesTestServer(t, cfg)
	request(base, portCleanupPath+"?x=1", raw, 400)
	for _, text := range []string{raw + " ", raw + "{}", raw + strings.Repeat(" ", 1024), strings.Replace(raw, "{", "{\"withdrawal\":3,", 1), strings.Replace(raw, q.Nonce.String(), uuid.Nil.String(), 1), strings.Replace(raw, e.Node.String(), uuid.NewString(), 1), strings.Replace(raw, "\"withdrawal\":3", "\"withdrawal\":2", 1)} {
		request(base, portCleanupPath, text, 400)
	}
	if reads.Load() != 0 {
		t.Fatal("invalid request reached local journal")
	}
	request(base, portCleanupPath, raw, 200)
	for _, v := range []string{e.Generation.String(), e.Reservation.String(), e.Installation.String()} {
		request(base, portCleanupPath, strings.Replace(raw, v, uuid.NewString(), 1), 409)
	}
	changed := q
	changed.Scope = strings.Repeat("f", 64)
	request(base, portCleanupPath, encode(changed), 409)
	corrupt.Store(true)
	request(base, portCleanupPath, raw, 409)
	if reads.Load() != 6 {
		t.Fatal("unexpected number of observations")
	}
}
