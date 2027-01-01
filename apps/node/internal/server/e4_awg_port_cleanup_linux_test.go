//go:build linux

package server

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/awgports"
)

// Only the exit's local DNAT observation is simulated. Construct the
// mapping digest independently from the exported facts, not the request.
func fixtureCleanup(root string, id uuid.UUID) (awgports.CleanupEvidence, error) {
	var empty awgports.CleanupEvidence
	invalid := errors.New("invalid synthetic port observation")
	file, err := os.OpenFile(filepath.Join(root, id.String()+".port"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return empty, invalid
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.Mode() != 0600 || info.Size() <= 0 || info.Size() > 8192 {
		return empty, invalid
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Geteuid() || st.Nlink != 1 {
		return empty, invalid
	}
	data, err := io.ReadAll(io.LimitReader(file, 8193))
	var fixture struct {
		Publication struct {
			Request struct {
				ID, DeviceID, AttemptID uuid.UUID
				RouteRevision           uint64
				Transport               string
				First, Last, PeerFirst  uint16
			}
			Proof struct {
				ExitNodeID, LeaseID, LinkID uuid.UUID
				LeaseVersion                int64
				LocalIP, PeerIP             netip.Addr
				RouteDeadline               time.Time
			}
			Installation, Generation uuid.UUID
			RouteDigest              string
		}
		Result struct {
			Attempt              uuid.UUID
			Intent, RecordSHA256 [32]byte
		}
	}
	if err != nil || int64(len(data)) != info.Size() || json.Unmarshal(data, &fixture) != nil {
		return empty, invalid
	}
	p, a := fixture.Publication, fixture.Result
	r, b := p.Request, p.Proof
	plan, err := hex.DecodeString(p.RouteDigest)
	if err != nil || len(plan) != 32 {
		return empty, invalid
	}
	scope := awgports.MappingDigest(r.ID, 2, r.DeviceID, b.LeaseID, b.LeaseVersion, b.LocalIP.String(), b.PeerIP.String(), r.Transport, r.First, r.Last, r.PeerFirst, b.LinkID, r.AttemptID, r.RouteRevision, [32]byte(plan), b.RouteDeadline.Unix())
	return awgports.CleanupEvidence{Node: b.ExitNodeID, Generation: p.Generation, Installation: p.Installation, Reservation: r.ID, Scope: scope, Attempt: a.Attempt, Intent: a.Intent, Record: a.RecordSHA256}, nil
}

func startPortExit(t *testing.T, d personalBridgeDir, cfg Config, config *tls.Config) func() {
	t.Helper()
	config = config.Clone()
	cert, e1 := base64.StdEncoding.DecodeString(string(d.read(t, "port.pem")))
	key, e2 := base64.StdEncoding.DecodeString(string(d.read(t, "port.priv")))
	pair, e3 := tls.X509KeyPair(cert, key)
	if e1 != nil || e2 != nil || e3 != nil {
		t.Fatal("synthetic exit identity")
	}
	config.Certificates = []tls.Certificate{pair}
	payload := *cfg.Payload
	payload.NodeID = bridgeUUID(t, string(d.read(t, "port.exit")))
	cfg.Payload = &payload
	cfg.AWGPortCleanup = func(_ context.Context, id, _ uuid.UUID) (awgports.CleanupEvidence, error) {
		return fixtureCleanup(string(d), id)
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal("create port exit")
	}
	ln, err := net.Listen("unix", filepath.Join(string(d), "port.sock"))
	if err != nil {
		t.Fatal("listen port exit")
	}
	var mu sync.Mutex
	count := 0
	var commands []uuid.UUID
	seen := make(map[uuid.UUID]bool)
	var prior []byte
	var gate chan struct{}
	routes := s.routes()
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == portWithdrawalPath {
			// A legacy exit has no write route. Only the first, fully pinned
			// dispatch may reach this branch. No proof comes from the 404.
			b, e := io.ReadAll(io.LimitReader(r.Body, 1025))
			var q portWithdrawalQuery
			if e != nil || json.Unmarshal(b, &q) != nil || q.Withdrawal != 3 || q.Nonce == uuid.Nil {
				t.Error("malformed withdrawal")
				w.WriteHeader(400)
				return
			}
			proof, e := fixtureCleanup(string(d), q.Installation)
			rec := httptest.NewRecorder()
			routes.ServeHTTP(rec, r)
			mu.Lock()
			if e != nil || !proof.Valid() || proof.Reservation != q.Reservation || proof.Node != q.Node || proof.Generation != q.Generation || hex.EncodeToString(proof.Intent[:]) != q.Intent || hex.EncodeToString(proof.Scope[:]) != q.Scope || seen[q.Nonce] || count >= 4 || rec.Code != 404 {
				t.Error("unexpected withdrawal on read-only exit")
			}
			commands = append(commands, q.Installation)
			seen[q.Nonce] = true
			stall := len(commands) == 3
			mu.Unlock()
			if stall {
				// Suppress one command reply until the panel closes this connection.
				// A separate receipt request still has its full observation budget.
				select {
				case <-r.Context().Done():
				case <-time.After(2500 * time.Millisecond):
					t.Error("withdrawal did not cancel")
				}
				return
			}
			w.WriteHeader(rec.Code)
			return
		}
		recorder := httptest.NewRecorder()
		routes.ServeHTTP(recorder, r)
		if recorder.Code != 200 || r.URL.Path != portCleanupPath {
			t.Errorf("port receipt status %d", recorder.Code)
			w.WriteHeader(409)
			return
		}
		mu.Lock()
		count++
		countAtGate := count
		step := count % 4
		if step == 3 {
			gate = make(chan struct{})
		}
		barrier := gate
		if step == 0 {
			close(barrier)
		}
		if step == 1 {
			prior = append([]byte{}, recorder.Body.Bytes()...)
		}
		stale := prior
		mu.Unlock()
		switch step {
		case 1:
			w.WriteHeader(503)
		case 2:
			if string(stale) == recorder.Body.String() {
				t.Error("reused port challenge")
			}
			_, _ = w.Write(stale)
		case 3, 0:
			select {
			case <-barrier:
				if countAtGate <= 4 {
					// A valid receipt taking longer than the old 600ms remainder
					// must still be usable after a command timeout.
					select {
					case <-time.After(800 * time.Millisecond):
					case <-r.Context().Done():
						t.Error("short receipt budget")
						return
					}
				}
			case <-time.After(2 * time.Second):
				t.Error("missing concurrent reader")
				w.WriteHeader(409)
				return
			}
			_, _ = w.Write(recorder.Body.Bytes())
		}
	})
	server := &http.Server{Handler: h, ReadTimeout: 4 * time.Second, WriteTimeout: 5 * time.Second}
	done := make(chan error, 1)
	go func() { done <- server.Serve(tls.NewListener(ln, config.Clone())) }()
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if server.Shutdown(ctx) != nil {
			t.Error("port exit shutdown")
			_ = server.Close()
		}
		select {
		case err := <-done:
			if !errors.Is(err, http.ErrServerClosed) {
				t.Error("port exit stopped")
			}
		case <-ctx.Done():
			t.Error("port exit timeout")
		}
		mu.Lock()
		defer mu.Unlock()
		if len(commands) != 4 || commands[0] == uuid.Nil || commands[0] != commands[1] || commands[1] != commands[2] || commands[2] != commands[3] {
			t.Error("wrong number or scope of pinned command attempts")
		}
		if count != 8 {
			t.Errorf("unexpected cleanup calls %d", count)
		}
	}
}
