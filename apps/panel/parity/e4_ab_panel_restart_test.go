package parity_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	panelapp "github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
)

// Only the isolated A/B rehearsal runs real API and subscription processes.
// Keep the original database, cache, certificates, cookie jar and client tokens.
type abPanelRuntime struct {
	root, binary     string
	api, sub         abService
	snapshot         string
	pids             map[int]bool
	devices          [2]awgdevices.Device
	tokens, baseline [2]string
	control          panelapp.AWGPeerRoute
	session          string
}

type abService struct {
	role, addr string
	env        []string
	cmd        *exec.Cmd
	done       chan struct{}
}

func newABPanel(t *testing.T, env map[string]string, sub settings.Sub) *abPanelRuntime {
	t.Helper()
	joint := os.Getenv("ICESLAB_E4_AWG_AB_JOINT") == "1"
	if joint != (os.Getenv("ICESLAB_E4_AWG_AB_CRASH") == "1") || joint == (os.Getenv(abInterruptEnv) == "1") || os.Getenv("ICESLAB_E4_AWG_AB") != "1" || !sub.RequireProductAccess {
		t.Fatal("AB restart mode")
	}
	root := os.Getenv("ICESLAB_E4_AWG_BRIDGE_DIR")
	bin := filepath.Join(filepath.Dir(abApplyExecutable(t, root)), "iceslab")
	st, err := os.Lstat(bin)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0122 != 0100 {
		t.Fatal("AB restart binary")
	}
	p := &abPanelRuntime{root: root, binary: bin, pids: make(map[int]bool),
		api:      abService{role: "api", addr: env["ICESLAB_STAND_LISTEN"]},
		sub:      abService{role: "sub", addr: sub.Listen},
		snapshot: env["ICESLAB_STAND_API_SNAPSHOT_LISTEN"],
	}
	for _, addr := range []string{p.api.addr, p.sub.addr, p.snapshot} {
		if host, _, err := net.SplitHostPort(addr); err != nil || host != "127.0.0.1" {
			t.Fatal("AB restart listener")
		}
	}
	for k, v := range env {
		p.api.env = append(p.api.env, k+"="+v)
	}
	for _, k := range []string{"PGUSER", "PGPASSWORD"} {
		if v, ok := os.LookupEnv(k); ok {
			p.api.env = append(p.api.env, k+"="+v)
		}
	}
	p.sub.env = []string{
		"SUB_LISTEN=" + sub.Listen, "SUB_REQUIRE_PRODUCT_ACCESS=true",
		"SUB_SNAPSHOT_URL=" + sub.SnapshotURL, "SUB_TLS_CERT=" + sub.CertFile,
		"SUB_TLS_KEY=" + sub.KeyFile, "SUB_TLS_CA=" + sub.CAFile,
		"SUBSCRIPTION_PUBLIC_URL=" + sub.PublicOrigin, "SUBSCRIPTION_PATH_PREFIX=" + sub.PathPrefix,
		"SUB_TRUST_PROXY_HOPS=0", "RATE_LIMIT_SUB_IP_PER_MIN=1000", "RATE_LIMIT_SUB_PER_MIN=1000", "SUB_JOURNAL_CAPACITY=100",
	}
	return p
}

func (p *abPanelRuntime) start(t *testing.T, ctx context.Context, s *abService) {
	t.Helper()
	cmd := exec.CommandContext(ctx, p.binary, s.role)
	cmd.Env = s.env
	if cmd.Start() != nil {
		t.Fatal("AB restart launch-" + s.role)
	}
	s.cmd = cmd
	done := make(chan struct{})
	s.done = done
	go func() { _ = cmd.Wait(); close(done) }()
	if p.pids[cmd.Process.Pid] {
		t.Fatal("AB restart pid")
	}
	p.pids[cmd.Process.Pid] = true
	client := &http.Client{Timeout: 400 * time.Millisecond}
	defer client.CloseIdleConnections()
	until := time.After(6 * time.Second)
	for {
		resp, err := client.Get("http://" + s.addr + "/-/live")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		select {
		case <-done:
			t.Fatal("AB restart exited-" + s.role)
		case <-until:
			t.Fatal("AB restart timeout-" + s.role)
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func (p *abPanelRuntime) stop(t *testing.T) {
	t.Helper()
	for _, s := range []*abService{&p.sub, &p.api} {
		if s.cmd == nil {
			continue
		}
		_ = s.cmd.Process.Kill()
		select {
		case <-s.done:
		case <-time.After(3 * time.Second):
			t.Error("AB restart cleanup")
		}
	}
}

func (p *abPanelRuntime) arm(t *testing.T, f productAccessOperator, v peerVLESS, a, b awgdevices.Device, control panelapp.AWGPeerRoute) {
	t.Helper()
	p.devices = [2]awgdevices.Device{a, b}
	p.control = control
	p.session = abSession(t, f)
	p.tokens[0] = v.token
	if err := f.pool.QueryRow(f.ctx, "SELECT subscription_token FROM users WHERE id=$1", v.fixture.userB).Scan(&p.tokens[1]); err != nil || a.OwnerID != v.fixture.userA || b.OwnerID != v.fixture.userB || p.tokens[0] == "" || p.tokens[1] == "" || p.tokens[0] == p.tokens[1] {
		t.Fatal("AB restart owners")
	}
}

func abSession(t *testing.T, f productAccessOperator) string {
	t.Helper()
	u, err := url.Parse(f.origin)
	if err == nil {
		for _, cookie := range f.client.Jar.Cookies(u) {
			if cookie.Name == "iceslab_auth" && cookie.Value != "" {
				return cookie.Value
			}
		}
	}
	t.Fatal("AB restart cookie")
	return ""
}

func abAnonymousRaw(t *testing.T, f productAccessOperator, token string) (int, string) {
	t.Helper()
	if f.anon.Jar != nil {
		t.Fatal("AB restart anonymous")
	}
	f.client = f.anon
	status, raw := rawSubscription(t, f, token)
	if status == http.StatusServiceUnavailable && strings.TrimSpace(raw) != `{"error":"SUBSCRIPTION_UNAVAILABLE","message":"Subscription data is unavailable"}` {
		t.Fatal("AB restart refusal")
	}
	return status, raw
}

// A second revoke of an already revoked grant cannot isolate a version conflict.
// Use the other owner's still valid lease to exercise stale and current writes
// on one active decision. No route is applied for this temporary decision.
func (p *abPanelRuntime) controlCAS(t *testing.T, f productAccessOperator) {
	t.Helper()
	a, b := p.devices[0], p.devices[1]
	awgGrantAssign(t, f, b, p.control, 2)
	awgGrantRead(t, f, b, 3, "assigned")
	expectAWGGrantStatus(t, f, true, http.MethodPut, awgGrantPath(b.DeviceID), map[string]any{"action": "revoke", "expectedVersion": 2}, f.origin, http.StatusConflict)
	awgGrantRead(t, f, b, 3, "assigned")
	awgGrantRevoke(t, f, b, 3)
	awgGrantRead(t, f, b, 4, "revoked")
	awgGrantRead(t, f, a, 4, "revoked")
	if abSession(t, f) != p.session {
		t.Fatal("AB restart session")
	}
}

func (p *abPanelRuntime) check(t *testing.T, f productAccessOperator, phase string, after bool) {
	t.Helper()
	version, state := int64(3), "assigned"
	if phase == "withdrawn" {
		version, state = 4, "revoked"
	}
	if p.tokens[0] == "" || abSession(t, f) != p.session {
		t.Fatal("AB restart unarmed")
	}
	path := awgGrantPath(p.devices[0].DeviceID)
	expectAWGGrantStatus(t, f, false, http.MethodGet, path, nil, f.origin, http.StatusUnauthorized)
	if after {
		expectAWGGrantStatus(t, f, true, http.MethodPut, path, map[string]any{"action": "revoke", "expectedVersion": version - 1}, f.origin, http.StatusConflict)
	}
	awgGrantRead(t, f, p.devices[0], version, state)
	awgGrantRead(t, f, p.devices[1], 2, "revoked")
	for i, token := range p.tokens {
		deadline := time.Now().Add(7 * time.Second)
		for {
			status, raw := abAnonymousRaw(t, f, token)
			// A cold mirror can be unavailable. Never poll past an incorrect successful response.
			if after && status == 503 && time.Now().Before(deadline) {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			if status != 200 || !vlessWireScope(raw, p.devices[i].OwnerID, "127.0.0.1:444", "127.0.0.1:443", phase == "joint" && i == 0) {
				t.Fatal("AB restart scope-" + phase)
			}
			if after && p.baseline[i] != raw {
				t.Fatal("AB restart drift")
			}
			p.baseline[i] = raw
			break
		}
	}
}

func abRequireClosed(t *testing.T, addrs ...string) {
	t.Helper()
	for _, addr := range addrs {
		c, err := net.DialTimeout("tcp4", addr, 300*time.Millisecond)
		if c != nil {
			_ = c.Close()
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			t.Fatal("AB restart port")
		}
	}
}

func (p *abPanelRuntime) down(t *testing.T, f productAccessOperator, phase string) {
	t.Helper()
	p.check(t, f, phase, false)
	for _, s := range []*abService{&p.sub, &p.api} {
		if s.cmd.Process.Kill() != nil {
			t.Fatal("AB restart kill")
		}
		select {
		case <-s.done:
		case <-time.After(3 * time.Second):
			t.Fatal("AB restart wait")
		}
		if status, ok := s.cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != os.Kill {
			t.Fatal("AB restart signal")
		}
		s.cmd = nil
	}
	f.client.CloseIdleConnections()
	f.anon.CloseIdleConnections()
	abRequireClosed(t, p.sub.addr, p.api.addr, p.snapshot)
	writeE4BridgeMarker(t, filepath.Join(p.root, "ab-restart."+phase+".down"))
}

func (p *abPanelRuntime) up(t *testing.T, f productAccessOperator, phase string) {
	t.Helper()
	abRequireClosed(t, p.sub.addr, p.api.addr, p.snapshot)
	p.start(t, f.ctx, &p.sub)
	for _, token := range p.tokens {
		status, _ := abAnonymousRaw(t, f, token)
		if status != http.StatusServiceUnavailable {
			t.Fatal("AB restart cold")
		}
	}
	abRequireClosed(t, p.api.addr, p.snapshot)
	p.start(t, f.ctx, &p.api)
	p.check(t, f, phase, true)
	if phase == "withdrawn" {
		p.controlCAS(t, f)
	}
	writeE4BridgeMarker(t, filepath.Join(p.root, "ab-restart."+phase+".verified"))
}
