//go:build linux

package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core/xray"
	"github.com/icecompany-tech/iceslab/apps/node/internal/geo"
)

// Only the panel test consumes the PostgreSQL export. This process obtains
// all entry settings and user changes through the production mTLS handlers.
func TestNoAdsProfileAgent(t *testing.T) {
	queued := os.Getenv("ICESLAB_NO_ADS_QUEUE") == "1"
	if !queued && os.Getenv("ICESLAB_NO_ADS_PAIR") != "1" {
		t.Skip("requires isolated pair runner")
	}
	ns, e := os.Readlink("/proc/self/ns/net")
	ifaces, err := net.Interfaces()
	home := os.Getenv("HOME")
	dir := personalBridgeDir(filepath.Join(home, "pair"))
	if queued {
		dir = personalBridgeDir(home)
	}
	fi, stat := os.Lstat(string(dir))
	parent := os.Getenv("ICESLAB_NO_ADS_PARENT")
	if e != nil || parent == "" || ns == parent || err != nil || len(ifaces) != 1 || ifaces[0].Name != "lo" || stat != nil || !fi.IsDir() || fi.Mode().Perm() != 0700 || !filepath.IsAbs(home) {
		t.Fatal("invalid isolated agent")
	}
	recordFirewall(t)
	dir.wait(t, "setup", 15*time.Second)
	if queued {
		dir.wait(t, "listening", 15*time.Second)
		t.Setenv("SSL_CERT_FILE", filepath.Join(home, "resolver.crt"))
	}
	tmp := t.TempDir()
	a := xray.New(xray.Config{BinaryPath: os.Getenv("XRAY_BIN"), ConfigPath: filepath.Join(tmp, "entry.json"), Inbound: xray.InboundConfig{ListenHost: "127.0.0.1", ApiPort: revisionTCPPort(t)}}, slog.New(slog.DiscardHandler))
	if a.CoreVersion() != "26.3.27" {
		t.Fatal("unexpected Xray")
	}
	s := newServerWith(t, a)
	s.profileLifetime = t.Context()
	if queued {
		assets := t.TempDir()
		s.cfg.Geo = geo.NewStore(assets)
		t.Setenv("XRAY_LOCATION_ASSET", assets)
	}
	// A process stub acknowledges the synthetic Chain geometry. Independent
	// SOCKS listeners, not this stub, observe the actual Xray handoff.
	s.cfg.Chain = pickyChain(t)
	s.cfg.AWGAbsent = func() bool { return true }
	s.cfg.InboundsStorePath = filepath.Join(tmp, "inbounds.json")
	s.revisions = newUserRevisionStore(s.cfg.InboundsStorePath)
	t.Cleanup(func() {
		if a.Stop(context.Background()) != nil {
			t.Error("entry cleanup")
		}
	})
	mux := s.routes()
	var mu sync.Mutex
	var posts []string
	var beforeTicket string
	var replaced bool
	refused := false

	lab := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			http.Error(w, "missing identity", 403)
			return
		}
		// Session tickets are bound to a single running PID for two minutes.
		// The whole pair finishes in less than that interval.
		if !queued && r.Method == http.MethodGet && r.URL.Path == "/entryDrawingState" {
			mu.Lock()
			if len(posts) == 2 && beforeTicket == "" || len(posts) == 3 && !replaced {
				view, err := a.LiveSessions(r.Context())
				if err != nil || view.Ticket == "" {
					t.Error("first ACL ticket unavailable")
				} else if len(posts) == 2 {
					beforeTicket = view.Ticket
				} else {
					replaced = beforeTicket != "" && view.Ticket != beforeTicket
				}
			}
			mu.Unlock()
		}
		if r.Method == http.MethodPost {
			mu.Lock()
			posts = append(posts, r.URL.Path)
			if queued && (r.URL.Path == "/applyInboundsProfiled" || r.URL.Path == "/addUsers") {
				roster := r.URL.Path == "/addUsers"
				want := 1
				file := "push.sha"
				if roster {
					want = 2
					file = "roster.sha"
				}
				if len(posts) != want {
					mu.Unlock()
					t.Error("out of order full push")
					w.WriteHeader(409)
					return
				}
				mu.Unlock()
				raw, e := io.ReadAll(io.LimitReader(r.Body, 1<<20))
				if e != nil || len(raw) >= 1<<20 || os.WriteFile(filepath.Join(home, file), []byte(fmt.Sprintf("%x", sha256.Sum256(raw))), 0600) != nil {
					t.Error("record full push")
					w.WriteHeader(500)
					return
				}
				r.Body = io.NopCloser(bytes.NewReader(raw))
				if roster {
					if os.WriteFile(filepath.Join(home, "roster.waiting"), nil, 0600) != nil {
						t.Error("roster barrier")
						w.WriteHeader(500)
						return
					}
					for {
						if fi, err := os.Lstat(filepath.Join(home, "roster.release")); err == nil && fi.Mode() == 0600 {
							break
						}
						select {
						case <-r.Context().Done():
							t.Error("roster cancelled")
							return
						case <-time.After(10 * time.Millisecond):
						}
					}
				}
				mux.ServeHTTP(w, r)
				return
			}
			if queued {
				var cmd struct {
					UserID              string
					Revision            int64
					DrawingDigest       string
					RequiredRosterEpoch string
					Add                 json.RawMessage
				}
				watched := r.URL.Path == "/reconcileEntryUserWatchedProfiled"
				var raw []byte
				var err error
				if watched {
					b := bufio.NewReaderSize(r.Body, maxRequestBodyBytes+1)
					raw, err = b.ReadSlice('\n')
					r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(raw), b))
				} else {
					raw, err = io.ReadAll(io.LimitReader(r.Body, 1<<20))
					r.Body = io.NopCloser(bytes.NewReader(raw))
				}
				if err != nil || json.Unmarshal(raw, &cmd) != nil || cmd.Revision <= 0 {
					mu.Unlock()
					t.Error("invalid queued command")
					w.WriteHeader(400)
					return
				}
				profile := watched || r.URL.Path == "/reconcileEntryUserProfiled"
				remove := r.URL.Path == "/reconcileUser" && (len(cmd.Add) == 0 || string(cmd.Add) == "null")
				if !profile && !remove {
					mu.Unlock()
					t.Error("unexpected queue downgrade")
					w.WriteHeader(400)
					return
				}
				who, armed := os.ReadFile(filepath.Join(home, "refuse"))
				reject := profile && !refused && armed == nil && cmd.UserID == string(who)
				if reject {
					refused = true
				}
				h, e := os.OpenFile(filepath.Join(home, "received"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
				if e != nil {
					mu.Unlock()
					t.Error("queue observation")
					w.WriteHeader(500)
					return
				}
				proof := cmd.DrawingDigest
				if cmd.RequiredRosterEpoch != "" {
					proof += " " + cmd.RequiredRosterEpoch
				}
				_, e = fmt.Fprintf(h, "%s %d %t %s %s\n", cmd.UserID, cmd.Revision, reject, r.URL.Path, proof)
				if h.Close() != nil || e != nil {
					mu.Unlock()
					t.Error("queue observation write")
					w.WriteHeader(500)
					return
				}
				if reject {
					mu.Unlock()
					if watched {
						if http.NewResponseController(w).EnableFullDuplex() != nil {
							t.Error("missing duplex refusal")
						}
					}
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
			}
			mu.Unlock()
		}
		mux.ServeHTTP(w, r)
	}))
	lab.TLS = dir.serverTLS(t, s)
	if queued {
		if lab.Listener.Close() != nil {
			t.Fatal("close unused listener")
		}
		listener, err := net.Listen("unix", filepath.Join(home, "agent.sock"))
		if err != nil {
			t.Fatal("queue agent socket")
		}
		lab.Listener = listener
	}
	lab.StartTLS()
	defer lab.Close()
	if queued {
		dir.signal(t, "ready")
		if os.Getenv("ICESLAB_NO_ADS_STALL") == "1" {
			if os.Getenv("ICESLAB_NO_ADS_OUTAGE") != "1" {
				t.Fatal("stall requires outage")
			}
			dir.wait(t, "stall", 95*time.Second)
			func() {
				s.pushMu.Lock()
				defer s.pushMu.Unlock()
				watch := s.profileWatch
				if watch == nil || !watch.live() || !a.Healthy() {
					t.Fatal("no armed entry before stall")
				}
				before, err := net.DialTimeout("tcp4", "127.0.0.1:12443", 500*time.Millisecond)
				if err != nil {
					t.Fatal("missing listener before stall")
				}
				_ = before.Close()
				dir.signal(t, "held")
				// Keep pushMu locked until the watchdog actually stops the core.
				until := time.Now().Add(10 * time.Second)
				for watch.live() || a.Healthy() {
					if time.Now().After(until) {
						t.Fatal("stale entry survived stalled push")
					}
					time.Sleep(20 * time.Millisecond)
				}
				conn, err := net.DialTimeout("tcp4", "127.0.0.1:12443", 250*time.Millisecond)
				if err == nil {
					_ = conn.Close()
					t.Fatal("interrupted listener remained open")
				}
				watch.mu.Lock()
				stopped := watch.interrupted
				watch.mu.Unlock()
				if !stopped || !errors.Is(err, syscall.ECONNREFUSED) {
					t.Fatal("unconfirmed watchdog stop or unexpected port refusal")
				}
			}()
			for until := time.Now().Add(6 * time.Second); ; {
				s.pushMu.Lock()
				closed := s.profileWatch == nil && a.Healthy()
				s.pushMu.Unlock()
				if closed {
					st, err := readStored(s.cfg.InboundsStorePath)
					if err != nil || st.Entry == nil || st.Entry.Watched || !st.Entry.Interrupted || unguardedProfilePush(st.ApplyInboundsRequest) {
						t.Fatal("unsafe restart after stalled push")
					}
					conn, e := net.DialTimeout("tcp4", "127.0.0.1:12443", 200*time.Millisecond)
					if e == nil {
						_ = conn.Close()
						break
					}
				}
				if time.Now().After(until) {
					t.Fatal("ordinary listener failed to recover")
				}
				time.Sleep(25 * time.Millisecond)
			}
			dir.signal(t, "restarted")
		}
		end := time.Now().Add(145 * time.Second)
		for {
			if _, err := os.Lstat(filepath.Join(home, "abort")); err == nil {
				t.Fatal("panel aborted queue")
			}
			if fi, err := os.Lstat(filepath.Join(home, "done")); err == nil && fi.Mode() == 0600 {
				break
			}
			if time.Now().After(end) {
				t.Fatal("queue agent timeout")
			}
			time.Sleep(50 * time.Millisecond)
		}
		mu.Lock()
		defer mu.Unlock()
		outage := os.Getenv("ICESLAB_NO_ADS_OUTAGE") == "1"
		if !a.Healthy() || refused == outage || len(posts) < 9 || posts[0] != "/applyInboundsProfiled" || posts[1] != "/addUsers" {
			t.Fatal("missing live queue operations")
		}
		return
	}
	_, port, err := net.SplitHostPort(lab.Listener.Addr().String())
	if err != nil || os.WriteFile(filepath.Join(string(dir), "port"), []byte(port), 0600) != nil {
		t.Fatal("agent address")
	}
	dir.signal(t, "ready")
	dir.wait(t, "done", 45*time.Second)
	mu.Lock()
	defer mu.Unlock()
	if !a.Healthy() || len(posts) != 12 || posts[0] != "/applyInboundsProfiled" || posts[1] != "/addUsers" || posts[2] != "/reconcileEntryUserWatchedProfiled" || posts[3] != "/reconcileEntryUserWatchedProfiled" {
		t.Fatalf("unexpected agent state or command count %d", len(posts))
	}
	if !replaced {
		t.Fatal("first ACL left old Xray running")
	}
	for i, path := range posts[4:] {
		want := "/reconcileEntryUserProfiled"
		if i != 4 && i != 7 {
			want = "/reconcileEntryUserWatchedProfiled"
		}
		if i == 6 {
			want = "/v2" + want
		}
		if path != want {
			t.Fatal("unexpected downgrade")
		}
	}
}
