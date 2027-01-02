//go:build linux

package server

import (
	"bytes"
	"crypto/tls"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core/xray"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestLiveSharedTeamBridge(t *testing.T) {
	dir := personalBridgeDir(os.Getenv("ICESLAB_E4_BRIDGE_DIR"))
	if os.Getenv("ICESLAB_E4_SHARED_TEAM") != "1" || dir == "" {
		t.Skip("opt-in: requires a private shared team bridge and isolated Xray fixture")
	}
	for _, name := range []string{"ICESLAB_E4_MIGRATION_OWNER", "ICESLAB_E4_DEDICATED_RECOVERY", "ICESLAB_E4_AWG_AB", "ICESLAB_E4_AWG_PAIRED"} {
		if os.Getenv(name) == "1" {
			t.Fatal("shared team requires the standalone Xray bridge")
		}
	}
	runPersonalDeliveryBridge(t, dir, directProductCore(t), false, true)
}

type sharedTeamGrant struct {
	command dto.PersonalSourceCommand
	lease   *activePersonalSource
}

func (g *sharedTeamGrant) active(s *Server, a *xray.Adapter) bool {
	return g != nil && g.lease != nil && s.personalSource.current(g.command.UserID) == g.lease &&
		g.lease.adapter == a && g.lease.user.UserID == g.command.UserID && g.lease.user.XrayUUID == g.command.XrayUUID &&
		g.lease.revision == g.command.Revision && g.lease.deadline.UnixMilli() == g.command.ExpiresAt &&
		time.Now().Before(g.lease.deadline)
}

type sharedTeamBridge struct {
	mu               sync.Mutex
	grants           map[string]*sharedTeamGrant // keyed by VLESS credential
	memberA, memberB *sharedTeamGrant
	heldA            *bridgeStream
	withdrawal       *personalBridgeCommand
}

// The production decoder checks UUID syntax. Keep the two account IDs, two
// VLESS credentials, and ordinary control distinct even across identity types.
func (b *sharedTeamBridge) acceptsIdentity(cmd dto.PersonalSourceCommand, ordinaryID string) bool {
	if cmd.UserID == cmd.XrayUUID || cmd.UserID == ordinaryID || cmd.XrayUUID == ordinaryID ||
		b.grants[cmd.XrayUUID] != nil || len(b.grants) >= 2 {
		return false
	}
	for _, existing := range b.grants {
		if cmd.UserID == existing.command.UserID || cmd.UserID == existing.command.XrayUUID ||
			cmd.XrayUUID == existing.command.UserID {
			return false
		}
	}
	return true
}

func (b *sharedTeamBridge) handler(t *testing.T, s *Server, a *xray.Adapter, binding, ordinaryID string) http.Handler {
	routes := s.routes()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || (r.URL.Path != "/v2/reconcilePersonalSource" && r.URL.Path != "/reconcileUser") {
			http.NotFound(w, r)
			return
		}
		if !pinnedPanelClient(r, s.cfg.Payload.PanelClientFingerprint) {
			http.Error(w, "pinned panel required", http.StatusForbidden)
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
		if err != nil {
			t.Error("invalid shared team bridge request")
			http.Error(w, "invalid bridge request", http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		out := httptest.NewRecorder()
		b.mu.Lock()
		defer b.mu.Unlock()

		switch r.URL.Path {
		case "/v2/reconcilePersonalSource":
			cmd, err := readPersonalSource(bytes.NewReader(raw))
			if err != nil || !b.acceptsIdentity(cmd, ordinaryID) || cmd.BindingID != binding || cmd.LocalIP != bridgePersonalIP {
				t.Error("unexpected shared team grant identity or scope")
				http.Error(w, "unexpected team grant", http.StatusConflict)
				return
			}
			routes.ServeHTTP(out, r)
			if out.Code == http.StatusOK {
				expected := dto.PersonalSourceAck{OK: true, UserID: cmd.UserID, Revision: cmd.Revision, BindingID: cmd.BindingID,
					LeaseID: cmd.LeaseID, LeaseVersion: cmd.LeaseVersion, ExpiresAt: cmd.ExpiresAt}
				grant := &sharedTeamGrant{command: cmd, lease: s.personalSource.current(cmd.UserID)}
				var ack dto.PersonalSourceAck
				if readStrictJSON(bytes.NewReader(out.Body.Bytes()), &ack) != nil || ack != expected || !grant.active(s, a) {
					t.Error("shared team grant did not have an exact active acknowledgement")
					http.Error(w, "unconfirmed team grant", http.StatusServiceUnavailable)
					return
				}
				b.grants[cmd.XrayUUID] = grant
			}
		case "/reconcileUser":
			var cmd reconcileRequest
			if readStrictJSON(bytes.NewReader(raw), &cmd) != nil || len(cmd.Add) != 0 || b.heldA == nil ||
				b.withdrawal != nil || !b.memberA.active(s, a) || !b.memberB.active(s, a) ||
				cmd.UserID != b.memberA.command.UserID || cmd.Revision <= b.memberA.command.Revision {
				t.Error("unexpected shared team withdrawal owner, revision or phase")
				http.Error(w, "unexpected team withdrawal", http.StatusConflict)
				return
			}
			grant := b.memberA
			b.heldA.BeforeWithdrawal(t)
			if b.heldA.withdrawalAt.Load() == nil {
				http.Error(w, "missing team stream witness", http.StatusConflict)
				return
			}
			routes.ServeHTTP(out, r)
			ackAt := time.Now()
			if out.Code == http.StatusOK {
				var ack struct {
					OK       bool   `json:"ok"`
					UserID   string `json:"userId"`
					Revision int64  `json:"revision"`
				}
				if readStrictJSON(bytes.NewReader(out.Body.Bytes()), &ack) != nil || !ack.OK || ack.UserID != cmd.UserID ||
					ack.Revision != cmd.Revision || out.Header().Get(awgReceiptHeader) != "1" ||
					s.personalSource.current(grant.command.UserID) != nil || !b.memberB.active(s, a) || !ackAt.Before(grant.lease.deadline) {
					t.Error("shared team withdrawal did not have an exact acknowledgement")
					http.Error(w, "unconfirmed team withdrawal", http.StatusServiceUnavailable)
					return
				}
				b.withdrawal = &personalBridgeCommand{UserID: cmd.UserID, Revision: cmd.Revision,
					withdrawnXrayUUID: grant.command.XrayUUID, ackAt: ackAt, deadline: grant.lease.deadline}
			}
		}

		maps.Copy(w.Header(), out.Header())
		w.WriteHeader(out.Code)
		_, _ = out.Body.WriteTo(w)
	})
}

func checkSharedTeamBridge(t *testing.T, dir personalBridgeDir, s *Server, config *tls.Config, a *xray.Adapter, binary, binding string) {
	const marker = "shared-team-source/"
	var deniedHits atomic.Int64
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/withdrawn" {
			deniedHits.Add(1)
		}
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil || r.Method != http.MethodGet {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, marker+host)
	}))
	defer origin.Close()
	if addr, ok := origin.Listener.Addr().(*net.TCPAddr); !ok || addr.IP.String() != "127.0.0.1" {
		t.Fatal("shared team marker must use IPv4 loopback")
	}
	allow := func(client *http.Client, source string) {
		t.Helper()
		for until := time.Now().Add(5 * time.Second); ; time.Sleep(25 * time.Millisecond) {
			res, err := client.Get(origin.URL + "/probe")
			if err != nil && time.Now().Before(until) {
				continue
			}
			if err != nil {
				t.Fatal("shared team marker unavailable")
			}
			body, readErr := io.ReadAll(io.LimitReader(res.Body, 128))
			closeErr := res.Body.Close()
			if res.StatusCode != http.StatusOK || readErr != nil || closeErr != nil || string(body) != marker+source {
				t.Fatal("shared team marker or source mismatch")
			}
			return
		}
	}

	const ordinaryIP = "127.0.0.1"
	ordinary, ordinaryID := bridgeOrdinaryClient(t, s, binary, binding)
	allow(ordinary, ordinaryIP)
	team := &sharedTeamBridge{grants: make(map[string]*sharedTeamGrant, 2)}
	dir.serveAgent(t, config, team.handler(t, s, a, binding, ordinaryID))
	dir.signal(t, "ready")

	dir.wait(t, "client.uri", 55*time.Second)
	dir.wait(t, "team-b.uri", 55*time.Second)
	profileA := dir.profileAt(t, binding, "client.uri", 443)
	profileB := dir.profileAt(t, binding, "team-b.uri", 443)
	credentialA, credentialB := profileA.user.XrayUUID, profileB.user.XrayUUID
	if credentialA == credentialB || credentialA == ordinaryID || credentialB == ordinaryID {
		t.Fatal("shared team requires two distinct personal credentials and an ordinary control")
	}

	team.mu.Lock()
	grantA, grantB := team.grants[credentialA], team.grants[credentialB]
	validGrants := len(team.grants) == 2 && grantA.active(s, a) && grantB.active(s, a)
	team.mu.Unlock()
	if !validGrants {
		t.Fatal("issued team credentials do not match two active grants")
	}
	ownerA := grantA.command.UserID
	profileA.user.UserID = ownerA
	profileB.user.UserID = grantB.command.UserID

	clientA, readyA := personalSourceClient(t, binary, profileA)
	clientB, readyB := personalSourceClient(t, binary, profileB)
	allow(clientA, bridgePersonalIP)
	allow(clientB, bridgePersonalIP)
	allow(ordinary, ordinaryIP)
	heldA := openBridgeStream(t, clientA, bridgePersonalIP)
	heldB := openBridgeStreamWithContinuity(t, clientB, bridgePersonalIP, true)
	if _, err := os.Lstat(filepath.Join(string(dir), "revoked")); !os.IsNotExist(err) {
		t.Fatal("premature shared team withdrawal marker")
	}
	team.mu.Lock()
	team.memberA, team.memberB, team.heldA = grantA, grantB, heldA
	team.mu.Unlock()
	dir.signal(t, "connected")

	dir.wait(t, "revoked", min(55*time.Second, time.Until(grantA.lease.deadline), time.Until(grantB.lease.deadline)))
	team.mu.Lock()
	withdrawal := team.withdrawal
	team.mu.Unlock()
	requireWithdrawal := func() {
		t.Helper()
		if withdrawal == nil || withdrawal.UserID != ownerA || withdrawal.Revision <= grantA.command.Revision ||
			withdrawal.withdrawnXrayUUID != profileA.user.XrayUUID || s.personalSource.current(ownerA) != nil ||
			!grantB.active(s, a) || !time.Now().Before(withdrawal.deadline) || deniedHits.Load() != 0 {
			t.Fatal("shared team withdrawal or retained grant mismatch")
		}
	}
	requireWithdrawal()
	heldA.CheckClosed(t, withdrawal.ackAt, withdrawal.deadline)
	for range 2 {
		allow(clientB, bridgePersonalIP)
		allow(ordinary, ordinaryIP)
		var connected atomic.Bool
		trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
			if !info.Reused {
				connected.Store(true)
			}
		}}
		req, err := http.NewRequestWithContext(httptrace.WithClientTrace(t.Context(), trace), http.MethodGet, origin.URL+"/withdrawn", nil)
		if err != nil {
			t.Fatal("cannot prepare revoked team profile probe")
		}
		res, probeErr := clientA.Do(req)
		if res != nil {
			_ = res.Body.Close()
			t.Fatal("revoked team profile received an HTTP response")
		}
		if !u2Denied(probeErr, connected.Load(), readyA() && readyB() && a.Healthy()) || deniedHits.Load() != 0 {
			t.Fatal("revoked team profile did not prove rejection on the live binding")
		}
	}
	allow(clientB, bridgePersonalIP)
	allow(ordinary, ordinaryIP)
	requireWithdrawal()
	// Prove the original B stream independently of its successful fresh dials.
	// Reopening it would hide a shared-process restart during A's withdrawal.
	heldB.CheckContinuity(t, "the other team member's withdrawal")
	requireWithdrawal()
}
