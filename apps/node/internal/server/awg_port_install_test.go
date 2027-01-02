package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/awgports"
)

func TestAWGPortInstallMTLS(t *testing.T) {
	p, tc := shutdownTLS(t)
	q := awgports.InstallCommand{Node: uuid.New(), Generation: uuid.New(), Installation: uuid.New(), Reservation: uuid.New(), Version: 2,
		Device: uuid.New(), Lease: uuid.New(), LeaseVersion: 3, Local: netip.MustParseAddr("192.0.2.1"), Peer: netip.MustParseAddr("10.77.0.2"),
		Transport: "tcp", First: 24011, Last: 24012, PeerFirst: 31011, Link: uuid.New(), Attempt: uuid.New(), Revision: 7, Plan: strings.Repeat("a", 64), Until: time.Now().Unix() + 20, Nonce: uuid.New()}
	q.Scope = fmt.Sprintf("%x", q.Mapping())
	p.NodeID = q.Node.String()
	cfg := Config{Payload: p, Logger: slog.New(slog.DiscardHandler)}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: tc, DisableKeepAlives: true}, Timeout: 3 * time.Second}
	defer client.CloseIdleConnections()
	encode := func(v any) []byte { raw, _ := json.Marshal(v); return raw }
	intent := [32]byte{42}
	post := func(url string, body []byte, code int) {
		t.Helper()
		res, e := client.Post(url, "application/json", bytes.NewReader(body))
		if e != nil {
			t.Fatal("install request")
		}
		data, e := io.ReadAll(res.Body)
		if res.Body.Close() != nil || e != nil || res.StatusCode != code {
			t.Fatalf("install status %d want %d", res.StatusCode, code)
		}
		want := encode(portInstallReply{true, fmt.Sprintf("%x", sha256.Sum256(body)), fmt.Sprintf("%x", intent)})
		if code == 200 && !bytes.Equal(data, want) || code == 404 && string(data) != "404 page not found\n" || code != 200 && code != 404 && len(data) != 0 {
			t.Fatal("unexpected install reply")
		}
	}
	post(startAWGDevicesTestServer(t, cfg)+portPreparePath, encode(q), 404)
	original := q
	var calls atomic.Int32
	cfg.portInstaller = func(ctx context.Context, cmd awgports.InstallCommand) ([32]byte, error) {
		calls.Add(1)
		if cmd.Node != original.Node || cmd.Generation != original.Generation {
			return [32]byte{}, context.Canceled
		}
		return intent, nil
	}
	pin := p.PanelClientFingerprint
	p.PanelClientFingerprint = ""
	if _, err := New(cfg); err == nil {
		t.Fatal("missing panel pin")
	}
	p.PanelClientFingerprint = pin
	url := startAWGDevicesTestServer(t, cfg)
	raw := encode(q)
	post(url+portPreparePath+"?x=1", raw, 400)
	post(url+portPreparePath, append(raw, ' '), 400)
	post(url+portPreparePath, append([]byte(`{"version":2,`), raw[1:]...), 400)
	post(url+portArmPath, raw, 400)
	for i := 0; i < 7; i++ {
		bad := q
		switch i {
		case 0:
			bad.Node = uuid.New()
		case 1:
			bad.Version = 3
		case 2:
			bad.Local = bad.Peer
		case 3:
			bad.Plan = strings.Repeat("A", 64)
		case 4:
			bad.PeerFirst = 65535
		case 5:
			bad.LeaseVersion++
		case 6:
			bad.Until = time.Now().Unix() - 1
		}
		post(url+portPreparePath, encode(bad), 400)
	}
	post(url+portPreparePath, raw, 200)
	q.Nonce = uuid.New()
	q.Intent = fmt.Sprintf("%x", intent)
	post(url+portPreparePath, encode(q), 400)
	post(url+portArmPath, encode(q), 400)
	q.ArmBeforeMS = time.Now().Add(-time.Second).UnixMilli()
	post(url+portArmPath, encode(q), 400)
	q.ArmBeforeMS = time.Now().Add(3 * time.Second).UnixMilli()
	post(url+portArmPath, encode(q), 400)
	q.ArmBeforeMS = time.Now().Add(time.Second).UnixMilli()
	post(url+portArmPath, encode(q), 200)
	bad := q
	bad.Generation = uuid.New()
	post(url+portArmPath, encode(bad), 409)
	post(url+"/v1/awg/ports/arm", encode(q), 404)
	post(url+portCommitPath, encode(q), 400)
	q.CommitOf = q.Nonce
	post(url+portCommitPath, encode(q), 400)
	q.Nonce = uuid.New()
	post(url+portArmPath, encode(q), 400)
	post(url+portCommitPath, encode(q), 200)
	post(url+"/v2/awg/ports/commit", encode(q), 404)
	post(url+portOpenPath, encode(q), 400)
	q.OpenOf = q.Nonce
	post(url+portOpenPath, encode(q), 400)
	q.Nonce = uuid.New()
	post(url+portCommitPath, encode(q), 400)
	post(url+portArmPath, encode(q), 400)
	bad = q
	bad.OpenOf = bad.CommitOf
	post(url+portOpenPath, encode(bad), 400)
	bad = q
	bad.CommitOf = uuid.Nil
	post(url+portOpenPath, encode(bad), 400)
	post(url+portOpenPath, encode(q), 200)
	if calls.Load() != 5 {
		t.Fatal("invalid command reached installer")
	}
}
