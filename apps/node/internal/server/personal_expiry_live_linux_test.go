//go:build linux

package server

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/xray"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

// The upstream never ends a successful stream on its own. Check the source
// of every request so a retry over ordinary Direct cannot substitute for it.
type expiryProbe struct {
	target       *httptest.Server
	disconnected chan time.Time
	renewed      chan struct{}
	streams      atomic.Int32
	leaks        atomic.Int32
}

func newExpiryProbe(t *testing.T) *expiryProbe {
	t.Helper()
	p := &expiryProbe{disconnected: make(chan time.Time, 1), renewed: make(chan struct{})}
	p.target = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		switch r.URL.Path {
		case "/ordinary":
			if err == nil && host == "127.0.0.1" {
				_, _ = io.WriteString(w, "ordinary-ok")
				return
			}
		case "/renew":
			if err == nil && host == "127.0.0.1" {
				if _, err := io.WriteString(w, "a"); err != nil || http.NewResponseController(w).Flush() != nil {
					return
				}
				select {
				case <-r.Context().Done():
				case <-p.renewed:
					_, _ = io.WriteString(w, "b")
				}
				return
			}
		case "/stream":
			if err == nil && host == bridgePersonalIP && p.streams.Add(1) == 1 {
				defer func() { p.disconnected <- time.Now() }()
				flush := http.NewResponseController(w)
				tick := time.NewTicker(50 * time.Millisecond)
				defer tick.Stop()
				for {
					if _, err := io.WriteString(w, "x"); err != nil || flush.Flush() != nil {
						return
					}
					select {
					case <-r.Context().Done():
						return
					case <-tick.C:
					}
				}
			}
		}
		p.leaks.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(func() { p.target.CloseClientConnections(); p.target.Close() })
	if p.target.Listener.Addr().(*net.TCPAddr).IP.String() != "127.0.0.1" {
		t.Fatal("expected IPv4 loopback probe")
	}
	return p
}

func (p *expiryProbe) ordinary(t *testing.T, client *http.Client) {
	t.Helper()
	for until := time.Now().Add(5 * time.Second); time.Now().Before(until); time.Sleep(25 * time.Millisecond) {
		res, err := client.Get(p.target.URL + "/ordinary")
		if err != nil {
			continue
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, 128))
		closeErr := res.Body.Close()
		if res.StatusCode != http.StatusOK || err != nil || closeErr != nil || string(body) != "ordinary-ok" {
			t.Fatal("ordinary user did not use the expected loopback source")
		}
		return
	}
	t.Fatal("ordinary Xray user cannot reach the marker")
}

// A live ordinary request must survive an unrelated personal lease renewal.
// Read the second chunk on the same response past the old deadline.
func (p *expiryProbe) renew(t *testing.T, s *Server, ordinary *http.Client, cmd *dto.PersonalSourceCommand) {
	// The isolated runner reports the line number only.
	old := time.UnixMilli(cmd.ExpiresAt)
	client := *ordinary
	client.Timeout = 12 * time.Second
	res, err := client.Get(p.target.URL + "/renew")
	if err != nil {
		t.Fatal("could not open ordinary stream before renewal")
	}
	defer func() { _ = res.Body.Close() }()
	var buf [1]byte
	if _, err := io.ReadFull(res.Body, buf[:]); err != nil || buf[0] != 'a' || res.StatusCode != http.StatusOK || time.Until(old) < time.Second {
		t.Fatal("expected live ordinary stream before renewal")
	}
	cmd.Revision++
	if problem := s.reconcilePersonalSource(*cmd); problem != nil {
		t.Fatal("revision with same deadline was refused")
	}
	if active := s.personalSource.Load(); active == nil || active.deadline.UnixMilli() != old.UnixMilli() || active.revision != cmd.Revision {
		t.Fatal("repeat revision changed the deadline")
	}
	cmd.Revision++
	cmd.ExpiresAt = old.Add(5 * time.Second).UnixMilli()
	if problem := s.reconcilePersonalSource(*cmd); problem != nil {
		t.Fatal("personal renewal was refused")
	}
	time.Sleep(time.Until(old.Add(150 * time.Millisecond)))
	close(p.renewed)
	if _, err := io.ReadFull(res.Body, buf[:]); err != nil || buf[0] != 'b' {
		t.Fatal("ordinary Xray stream interrupted by personal renewal")
	}
}

func (p *expiryProbe) deny(t *testing.T, client *http.Client, ready func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.target.URL+"/expired", nil)
	if err != nil || !ready() {
		t.Fatal("expired client unavailable for a fresh connection")
	}
	res, err := client.Do(req)
	if err == nil {
		_ = res.Body.Close()
		t.Fatal("expired client received an HTTP response")
	}
	if !ready() || p.leaks.Load() != 0 || p.streams.Load() != 1 {
		t.Fatal("unexpected connection or client failure after expiry")
	}
}

// Hold the production push lock while the existing SOCKS stream is still
// transferring data. The client's timeout exceeds the grant and the grace
// period. Neither the test nor the upstream closes the stream to trigger expiry.
func (p *expiryProbe) streamUntilExpiry(t *testing.T, s *Server, client *http.Client, ready func() bool, deadline time.Time) {
	t.Helper()
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	var res *http.Response
	for {
		var err error
		res, err = client.Get(p.target.URL + "/stream")
		if err == nil {
			break
		}
		if p.streams.Load() != 0 || time.Until(deadline) < time.Second {
			t.Fatal("cannot open personal Xray stream")
		}
		time.Sleep(25 * time.Millisecond)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK || time.Until(deadline) < time.Second {
		t.Fatal("expected a live personal stream before expiry")
	}
	type observation struct {
		last, closed time.Time
		count        int
	}
	done := make(chan observation, 1)
	go func() {
		var observed observation
		var pulse [1]byte
		for {
			_, err := io.ReadFull(res.Body, pulse[:])
			if err != nil {
				observed.closed = time.Now()
				done <- observed
				return
			}
			if pulse[0] != 'x' {
				done <- observation{}
				return
			}
			observed.last = time.Now()
			observed.count++
		}
	}()
	// Bound the actual path independently of the SOCKS client's delayed
	// half-close. A quiet client alone is never evidence of withdrawal.
	upstreamCutoff := deadline.Add(time.Second)
	timer := time.NewTimer(time.Until(upstreamCutoff))
	defer timer.Stop()
	var upstream time.Time
	select {
	case upstream = <-p.disconnected:
		if upstream.Before(deadline) || upstream.After(upstreamCutoff) {
			t.Fatalf("upstream closed outside the expiry window: %v", upstream.Sub(deadline))
		}
	case <-timer.C:
		t.Fatal("upstream connection remained open after expiry")
	}

	// Xray can keep the local SOCKS socket open for about one second after
	// the server closes. Bound EOF separately and reject late data even if
	// the client eventually shuts down within its own grace period.
	clientCutoff := deadline.Add(3 * time.Second)
	clientTimer := time.NewTimer(time.Until(clientCutoff))
	defer clientTimer.Stop()
	select {
	case result := <-done:
		if result.count < 10 || result.last.Before(deadline.Add(-500*time.Millisecond)) ||
			result.last.After(deadline.Add(250*time.Millisecond)) ||
			result.closed.Before(deadline) || result.closed.After(clientCutoff) {
			t.Fatal("personal stream failed the data or client close deadline")
		}
		t.Logf("expiry offsets (ms): last=%d upstream=%d client=%d", result.last.Sub(deadline).Milliseconds(), upstream.Sub(deadline).Milliseconds(), result.closed.Sub(deadline).Milliseconds())
	case <-clientTimer.C:
		t.Fatal("client SOCKS stream stayed open after upstream withdrawal")
	}
	p.deny(t, client, ready)
}

func TestLivePersonalExpiryDuringPush(t *testing.T) {
	if os.Getenv("ICESLAB_E4_LIVE_EXPIRY") != "1" {
		t.Skip("opt-in: requires pinned Xray and the isolated personal-source namespace")
	}
	binary := directProductCore(t)
	recordFirewall(t)
	addrs, err := net.InterfaceAddrs()
	found := false
	for _, addr := range addrs {
		if addr.String() == bridgePersonalIP+"/32" {
			found = true
		}
	}
	if err != nil || !found {
		t.Fatal("missing personal source on isolated loopback")
	}

	dir := t.TempDir()
	a := xray.New(xray.Config{BinaryPath: binary, ConfigPath: filepath.Join(dir, "server.json"),
		Inbound: xray.InboundConfig{ListenHost: "127.0.0.1", ApiPort: revisionTCPPort(t)}}, slog.New(slog.DiscardHandler))
	if a.CoreVersion() != "26.3.27" {
		t.Fatal("expected pinned Xray 26.3.27")
	}
	t.Cleanup(func() {
		if a.Stop(context.Background()) != nil {
			t.Error("cannot stop isolated Xray")
		}
	})
	s := newServerWith(t, a)
	s.cfg.Payload.NodeID = uuid.NewString()
	s.cfg.InboundsStorePath = filepath.Join(dir, "inbounds.json")
	s.revisions = newUserRevisionStore(s.cfg.InboundsStorePath)
	s.cfg.AWGAbsent = func() bool { return true }
	binding := uuid.NewString()
	in := dto.InboundDto{ID: binding, Protocol: dto.ProtocolXray, Port: 443,
		Config: entryJSON(map[string]string{"subprotocol": "vless", "network": "raw", "security": "none", "inboundId": binding})}
	req := httptest.NewRequest(http.MethodPost, "/applyInbounds", bytes.NewReader(entryJSON(dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{in}})))
	out := httptest.NewRecorder()
	s.routes().ServeHTTP(out, req)
	if out.Code != http.StatusOK || s.accepted[binding] != a || !a.Healthy() {
		t.Fatal("VLESS binding was not accepted")
	}

	probe := newExpiryProbe(t)
	ordinary, ordinaryID := bridgeOrdinaryClient(t, s, binary, binding)
	probe.ordinary(t, ordinary)
	id := uuid.NewString()
	if id == ordinaryID {
		t.Fatal("expected independent synthetic identities")
	}
	private, ready := personalSourceClient(t, binary, personalSourceProfile{
		user: core.User{UserID: id, XrayUUID: id}, binding: binding, localIP: bridgePersonalIP,
		host: "127.0.0.1", port: 443, network: "raw", security: "none", encryption: "none",
	})
	private.Timeout = 15 * time.Second
	cmd := dto.PersonalSourceCommand{
		UserID: id, XrayUUID: id, BindingID: binding, LocalIP: bridgePersonalIP,
		LeaseID: uuid.NewString(), LeaseVersion: 1, Revision: 1, ExpiresAt: time.Now().Add(5 * time.Second).UnixMilli(),
	}
	if problem := s.reconcilePersonalSource(cmd); problem != nil {
		t.Fatal("short personal grant was refused")
	}
	t.Cleanup(func() {
		s.pushMu.Lock()
		defer s.pushMu.Unlock()
		s.forgetPersonalSourceLocked(id)
	})
	probe.ordinary(t, ordinary)
	probe.renew(t, s, ordinary, &cmd)
	// Compare against the accepted monotonic instant even if wall time
	// changes while Xray is running. Verify the requested Unix timestamp.
	active := s.personalSource.Load()
	if active == nil || active.revision != cmd.Revision || active.deadline.UnixMilli() != cmd.ExpiresAt {
		t.Fatal("renewed deadline does not match the command")
	}
	probe.streamUntilExpiry(t, s, private, ready, active.deadline)
	probe.ordinary(t, ordinary)
	if !a.Healthy() || s.personalSource.Load() != nil {
		t.Fatal("expected ordinary Xray recovery without a live personal grant")
	}
	probe.deny(t, private, ready)
	state := awaitClosedPersonalRevision(t, s, id)
	if state.Revision != cmd.Revision || state.PersonalSource.LeaseID != cmd.LeaseID {
		t.Fatal("expiry closed a different grant")
	}
}
