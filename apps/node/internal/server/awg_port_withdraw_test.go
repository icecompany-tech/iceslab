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
)

func TestAWGPortWithdrawMTLS(t *testing.T) {
	p, tc := shutdownTLS(t)
	q := portWithdrawalQuery{portCleanupQuery{uuid.New(), uuid.New(), uuid.New(), uuid.New(), 4, strings.Repeat("1", 64), uuid.New()}, strings.Repeat("2", 64)}
	p.NodeID = q.Node.String()
	cfg := Config{Payload: p, Logger: slog.New(slog.DiscardHandler)}
	raw, _ := json.Marshal(q)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: tc, DisableKeepAlives: true}, Timeout: 3 * time.Second}
	defer client.CloseIdleConnections()
	post := func(url string, body []byte, status int) {
		t.Helper()
		r, e := client.Post(url, "application/json", bytes.NewReader(body))
		if e != nil {
			t.Fatal("withdraw transport")
		}
		data, e := io.ReadAll(r.Body)
		if r.Body.Close() != nil || e != nil || r.StatusCode != status {
			t.Fatalf("withdraw status %d want %d", r.StatusCode, status)
		}
		sum := sha256.Sum256(body)
		want, _ := json.Marshal(portWithdrawalReply{true, hex.EncodeToString(sum[:])})
		if status == 200 && !bytes.Equal(data, want) || status != 200 && bytes.Contains(data, []byte(q.Intent)) {
			t.Fatal("invalid withdrawal reply")
		}
	}
	post(startAWGDevicesTestServer(t, cfg)+portWithdrawalPath, raw, 404)
	var calls atomic.Int32
	cfg.AWGPortWithdraw = func(_ context.Context, i, r, g uuid.UUID, ver int64, s, h [32]byte) error {
		calls.Add(1)
		if i != q.Installation || r != q.Reservation || g != q.Generation || ver != 4 || hex.EncodeToString(s[:]) != q.Scope || hex.EncodeToString(h[:]) != q.Intent {
			return context.Canceled
		}
		return nil
	}
	pin := p.PanelClientFingerprint
	p.PanelClientFingerprint = ""
	if _, err := New(cfg); err == nil {
		t.Fatal("untrusted mutator")
	}
	p.PanelClientFingerprint = strings.Repeat("a", 64)
	wrong := startAWGDevicesTestServer(t, cfg)
	if resp, e := client.Post(wrong+portWithdrawalPath, "application/json", bytes.NewReader(raw)); e == nil {
		resp.Body.Close()
		t.Fatal("foreign panel")
	} else if !strings.Contains(e.Error(), "remote error: tls:") {
		t.Fatal("expected TLS error")
	}
	p.PanelClientFingerprint = pin
	base := startAWGDevicesTestServer(t, cfg)
	url := base + portWithdrawalPath
	post(url+"?x", raw, 400)
	post(base+portCleanupPath, raw, 404)
	readOnly, _ := json.Marshal(q.portCleanupQuery)
	for _, b := range [][]byte{readOnly, append(bytes.Clone(raw), ' '), bytes.Replace(raw, []byte("{"), []byte(`{"withdrawal":4,`), 1), bytes.Replace(raw, []byte(`"withdrawal":4`), []byte(`"withdrawal":5`), 1), bytes.Replace(raw, []byte(q.Nonce.String()), []byte(uuid.Nil.String()), 1), bytes.Replace(raw, []byte(q.Node.String()), []byte(uuid.NewString()), 1), bytes.Replace(raw, []byte(q.Intent), []byte(strings.Repeat("0", 64)), 1)} {
		post(url, b, 400)
	}
	if calls.Load() != 0 {
		t.Fatal("invalid withdrawal reached local authority")
	}
	post(url, raw, 200)
	post(url, bytes.Replace(raw, []byte(q.Scope), []byte(q.Intent), 1), 409)
	post(url, bytes.Replace(raw, []byte(q.Generation.String()), []byte(uuid.NewString()), 1), 409)
	if calls.Load() != 3 {
		t.Fatal("unexpected withdrawal calls")
	}
}
