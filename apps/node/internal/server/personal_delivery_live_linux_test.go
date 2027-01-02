//go:build linux

package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/xray"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

const (
	bridgePersonalIP = "10.77.0.11"
	bridgeRecoveryIP = "10.77.0.12"
)

// Shared only by the disposable panel and node fixtures. Don't include a
// credential, process output, or paths from this directory in diagnostics.
type personalBridgeDir string

func (d personalBridgeDir) wait(t *testing.T, name string, timeout time.Duration) {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		fi, err := os.Lstat(filepath.Join(string(d), name))
		if err == nil {
			if fi.Mode() != 0600 {
				t.Fatalf("unsafe bridge signal %s", name)
			}
			// The writer creates the URI file before its first write. Unlike
			// the empty lifecycle markers, it must contain a profile.
			if (name != "client.uri" && name != "team-b.uri") || fi.Size() != 0 {
				return
			}
		} else if !os.IsNotExist(err) {
			t.Fatalf("invalid bridge signal %s", name)
		}
		select {
		case <-t.Context().Done():
			t.Fatal("bridge cancelled")
		case <-timer.C:
			t.Fatalf("timed out waiting for %s", name)
		case <-tick.C:
		}
	}
}

func (d personalBridgeDir) signal(t *testing.T, name string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(string(d), name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil || f.Close() != nil {
		t.Fatalf("cannot create bridge signal %s", name)
	}
}

func (d personalBridgeDir) read(t *testing.T, name string) []byte {
	t.Helper()
	const limit = 8192
	path := filepath.Join(string(d), name)
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || before.Size() <= 0 || before.Size() > limit {
		t.Fatal("invalid bridge file")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal("cannot read bridge file")
	}
	defer func() {
		if f.Close() != nil {
			t.Error("cannot close bridge file")
		}
	}()
	info, err := f.Stat()
	if err != nil || !os.SameFile(before, info) || info.Size() != before.Size() ||
		((name == "client.uri" || name == "team-b.uri" || name == "pause.uri" || name == "server.key" || name == "control.uri" || name == "control.add" || name == "control.id" || name == "migration.owner" || name == "migration.foreign") && info.Mode() != 0600) {
		t.Fatal("unexpected bridge file identity or permissions")
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	// The live Xray namespace maps the runner to root. The config-only AWG
	// fixture keeps the same unprivileged UID on both ends of the bridge.
	if !ok || stat.Nlink != 1 || int(stat.Uid) != os.Geteuid() {
		t.Fatal("expected a private file owned by the runner")
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(b)) != info.Size() {
		t.Fatal("incomplete bridge file")
	}
	return b
}

func bridgeUUID(t *testing.T, value string) string {
	t.Helper()
	id, err := uuid.Parse(value)
	if err != nil || id == uuid.Nil || id.String() != value {
		t.Fatal("invalid bridge UUID")
	}
	return value
}

func (d personalBridgeDir) profileAt(t *testing.T, binding, name string, port int) personalSourceProfile {
	t.Helper()
	raw := strings.TrimSuffix(string(d.read(t, name)), "\n")
	u, err := url.Parse(raw)
	if err != nil || strings.ContainsAny(raw, "\r\n\t ") || u.Scheme != "vless" || u.User == nil || u.Host != "127.0.0.1:"+strconv.Itoa(port) || u.Path != "" {
		t.Fatal("expected one issued loopback VLESS URI")
	}
	id := bridgeUUID(t, u.User.Username())
	if u.User.String() != id || !strings.HasPrefix(raw, "vless://"+id+"@") {
		t.Fatal("invalid VLESS credential")
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(q) != 3 || len(q["type"]) != 1 || len(q["security"]) != 1 || len(q["encryption"]) != 1 ||
		(q.Get("type") != "tcp" && q.Get("type") != "raw") || q.Get("security") != "none" || q.Get("encryption") != "none" {
		t.Fatal("unexpected issued VLESS options")
	}
	return personalSourceProfile{user: core.User{UserID: id, XrayUUID: id}, binding: binding, localIP: bridgePersonalIP,
		host: u.Hostname(), port: port, network: q.Get("type"), security: q.Get("security"), encryption: q.Get("encryption")}
}

func (d personalBridgeDir) serverTLS(t *testing.T, s *Server) *tls.Config {
	t.Helper()
	ca, cert, key := d.read(t, "ca.crt"), d.read(t, "server.crt"), d.read(t, "server.key")
	roots := x509.NewCertPool()
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil || !roots.AppendCertsFromPEM(ca) {
		t.Fatal("invalid synthetic node certificate material")
	}
	block, tail := pem.Decode(d.read(t, "client.crt"))
	if block == nil || block.Type != "CERTIFICATE" || len(bytes.TrimSpace(tail)) != 0 {
		t.Fatal("expected one panel leaf certificate")
	}
	client, err := x509.ParseCertificate(block.Bytes)
	if err != nil || client.IsCA {
		t.Fatal("invalid panel leaf certificate")
	}
	pin := sha256.Sum256(client.Raw)
	s.cfg.Payload.CACertPem, s.cfg.Payload.NodeCertPem, s.cfg.Payload.NodeKeyPem = string(ca), string(cert), string(key)
	s.cfg.Payload.PanelClientFingerprint = hex.EncodeToString(pin[:])
	return &tls.Config{
		MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert,
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.VerifiedChains) == 0 || len(state.PeerCertificates) == 0 || !client.Equal(state.PeerCertificates[0]) {
				return errors.New("unexpected panel certificate")
			}
			return nil
		},
	}
}

// Observe only successful commands handled by the real routes. A timeout
// of the original grant cannot be mistaken for an acknowledged revocation.
type personalBridgeCommand struct {
	ackAt, deadline   time.Time       // Local observations, never read from JSON.
	withdrawnXrayUUID string          // From the active lease, not the removal request.
	UserID            string          `json:"userId"`
	Revision          int64           `json:"revision"`
	BindingID         string          `json:"bindingId"`
	XrayUUID          string          `json:"xrayUuid"`
	LocalIP           string          `json:"localIp"`
	ExpiresAt         int64           `json:"expiresAt"`
	Add               json.RawMessage `json:"add"`
}

type personalBridgeStatus struct {
	http.ResponseWriter
	status int
	at     time.Time
}

func (w *personalBridgeStatus) WriteHeader(status int) {
	w.status = status
	w.at = time.Now()
	w.ResponseWriter.WriteHeader(status)
}

func (d personalBridgeDir) serve(t *testing.T, s *Server, config *tls.Config, stream *atomic.Pointer[bridgeStream], gre *abEntryHTTP, migrationOwner string) *atomic.Pointer[personalBridgeCommand] {
	t.Helper()
	var last atomic.Pointer[personalBridgeCommand]
	routes := s.routes()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || (r.URL.Path != "/v2/reconcilePersonalSource" && r.URL.Path != "/reconcileUser") {
			http.NotFound(w, r)
			return
		}
		var deadline time.Time
		var withdrawnXrayUUID string
		if r.URL.Path == "/reconcileUser" {
			prior := last.Load()
			if prior == nil {
				t.Error("removal without a grant")
				http.Error(w, "missing grant", 409)
				return
			}
			lease := s.personalSource.current(prior.UserID)
			if lease == nil || lease.revision != prior.Revision || lease.deadline.UnixMilli() != prior.ExpiresAt {
				t.Error("withdrawal did not find the same active node grant")
				http.Error(w, "inactive grant", 409)
				return
			}
			if migrationOwner != "" {
				if prior.UserID != migrationOwner || lease.user.UserID != migrationOwner ||
					lease.user.XrayUUID != prior.XrayUUID || lease.user.XrayUUID == migrationOwner {
					t.Error("withdrawal did not find the migration owner and VLESS credential")
					http.Error(w, "wrong grant identity", 409)
					return
				}
				withdrawnXrayUUID = lease.user.XrayUUID
			}
			deadline = lease.deadline
			stream.Load().BeforeWithdrawal(t)
		}
		var body bytes.Buffer
		r.Body = struct {
			io.Reader
			io.Closer
		}{io.TeeReader(r.Body, &body), r.Body}
		out := &personalBridgeStatus{ResponseWriter: w}
		routes.ServeHTTP(out, r)
		if out.status == http.StatusOK {
			var cmd personalBridgeCommand
			if json.Unmarshal(body.Bytes(), &cmd) != nil || len(cmd.Add) != 0 || (r.URL.Path == "/reconcileUser") != (cmd.ExpiresAt == 0) {
				t.Error("unexpected accepted bridge command")
				return
			}
			if migrationOwner != "" && r.URL.Path == "/reconcileUser" {
				// The removal wire carries the owner and revision only.
				if cmd.UserID != migrationOwner || cmd.XrayUUID != "" || s.personalSource.current(migrationOwner) != nil {
					t.Error("accepted withdrawal did not remove the migration owner's grant")
					return
				}
				cmd.withdrawnXrayUUID = withdrawnXrayUUID
			}
			cmd.ackAt, cmd.deadline = out.at, deadline
			last.Store(&cmd)
		}
	})
	var endpoint http.Handler = handler
	if gre != nil {
		endpoint = gre.handler(handler)
	}
	d.serveAgent(t, config, endpoint)
	return &last
}

func (d personalBridgeDir) serveAgent(t *testing.T, config *tls.Config, endpoint http.Handler) {
	t.Helper()
	listener, err := net.Listen("unix", filepath.Join(string(d), "agent.sock"))
	if err != nil {
		t.Fatal("cannot start local agent socket")
	}
	srv := &http.Server{Handler: endpoint, TLSConfig: config, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 15 * time.Second, IdleTimeout: 20 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	stopped := make(chan error, 1)
	go func() { stopped <- srv.ServeTLS(listener, "", "") }()
	t.Cleanup(func() {
		if srv.Close() != nil {
			t.Error("cannot close bridge server")
		}
		if err := <-stopped; !errors.Is(err, http.ErrServerClosed) {
			t.Error("bridge server failed")
		}
	})
}

func TestLivePersonalDeliveryBridge(t *testing.T) {
	dir := personalBridgeDir(os.Getenv("ICESLAB_E4_BRIDGE_DIR"))
	if dir == "" || os.Getenv("ICESLAB_DIRECT_PRODUCT_LIVE") != "1" {
		t.Skip("opt-in: needs a private panel bridge and isolated Xray fixture")
	}
	if os.Getenv("ICESLAB_E4_AWG_PAIRED") == "1" {
		t.Fatal("use the dedicated paired tunnel test")
	}
	migration := os.Getenv("ICESLAB_E4_MIGRATION_OWNER") == "1"
	if migration && (os.Getenv("ICESLAB_E4_DEDICATED_RECOVERY") == "1" || os.Getenv("ICESLAB_E4_AWG_AB") == "1") {
		t.Fatal("migration identity requires the standalone personal delivery bridge")
	}
	runPersonalDeliveryBridge(t, dir, directProductCore(t), migration, false)
}

func TestLivePairedSourceBridge(t *testing.T) {
	if os.Getenv("ICESLAB_E4_AWG_PAIRED") != "1" {
		t.Skip("opt-in paired TUN and VLESS lab")
	}
	if os.Getenv("ICESLAB_E4_MIGRATION_OWNER") == "1" {
		t.Fatal("migration identity requires the standalone personal delivery bridge")
	}
	dir := personalBridgeDir(os.Getenv("ICESLAB_E4_BRIDGE_DIR"))
	if (os.Getenv("ICESLAB_E4_AWG_DUAL_TUNNEL") == "1") == (os.Getenv("ICESLAB_E4_AWG_AB") == "1") || os.Getenv("ICESLAB_AWG_FENCE_LAB") != "1" || os.Getenv("ICESLAB_E4_DEDICATED_RECOVERY") != "" || filepath.Join(filepath.Dir(os.Getenv("ICESLAB_E4_AWG_BRIDGE_DIR")), "paired") != string(dir) {
		t.Fatal("paired tunnel lab required")
	}
	links := []string{"lo", "out0", "out1", "obs0", "awg0"}
	if os.Getenv("ICESLAB_E4_AWG_DUAL_TUNNEL") == "1" {
		links = append(links, "out2", "awg3")
	} else {
		links = []string{"lo", "plain0", "uplink"}
		for name, want := range map[string]string{"plain0": "192.0.2.18/30", "uplink": "198.51.100.1/30"} {
			link, err := net.InterfaceByName(name)
			if err != nil {
				t.Fatal("missing isolated exit interface")
			}
			addresses, err := link.Addrs()
			present, personal := false, false
			for _, address := range addresses {
				present = present || address.String() == want
				personal = personal || address.String() == bridgePersonalIP+"/32"
			}
			if err != nil || !present || personal != (name == "uplink") {
				t.Fatal("unexpected exit address")
			}
		}
	}
	runPersonalDeliveryBridge(t, dir, isolatedProductCore(t, links), false, false)
}

func runPersonalDeliveryBridge(t *testing.T, dir personalBridgeDir, binary string, migration, team bool) {
	t.Helper()
	recordFirewall(t)
	path := string(dir)
	fi, err := os.Lstat(path)
	if err != nil || !filepath.IsAbs(path) || filepath.Clean(path) != path || fi.Mode() != os.ModeDir|0700 {
		t.Fatal("expected an absolute private 0700 bridge directory")
	}
	stat, ok := fi.Sys().(*syscall.Stat_t)
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path || !ok || stat.Uid != 0 {
		t.Fatal("expected the runner's private bridge directory")
	}
	recovery := os.Getenv("ICESLAB_E4_DEDICATED_RECOVERY") == "1"
	addrs, err := net.InterfaceAddrs()
	found, foundRecovery := false, false
	for _, addr := range addrs {
		switch addr.String() {
		case bridgePersonalIP + "/32":
			found = true
		case bridgeRecoveryIP + "/32":
			foundRecovery = true
		}
	}
	if err != nil || !found {
		t.Fatal("missing personal address on isolated loopback")
	}
	if recovery && !foundRecovery {
		t.Fatal("missing recovery address on isolated loopback")
	}

	dir.wait(t, "setup", 50*time.Second)
	signals := []string{"ready", "client.uri", "connected", "revoked", "done", "agent.sock"}
	if team {
		signals = append(signals, "team-b.uri")
	}
	if migration {
		signals = append(signals, "migration.identity.checked", "migration.aborted", "migration.abort.checked")
	}
	if os.Getenv("ICESLAB_E4_AWG_AB") == "1" {
		signals = append(signals, "pause.uri", "pause.connected", "paused", "paused.checked")
	}
	if recovery {
		signals = append(signals, "isolated", "isolated.checked", "recovered", "recovered.checked")
	}
	for _, name := range signals {
		if _, err := os.Lstat(filepath.Join(path, name)); !os.IsNotExist(err) {
			t.Fatal("unexpected stale bridge state")
		}
	}
	var migrationOwner, migrationForeign string
	if migration {
		migrationOwner = bridgeUUID(t, strings.TrimSuffix(string(dir.read(t, "migration.owner")), "\n"))
		migrationForeign = bridgeUUID(t, string(dir.read(t, "migration.foreign")))
	}
	binding := bridgeUUID(t, strings.TrimSuffix(string(dir.read(t, "binding.id")), "\n"))
	node := bridgeUUID(t, strings.TrimSuffix(string(dir.read(t, "node.id")), "\n"))
	tmp := t.TempDir()
	a := xray.New(xray.Config{BinaryPath: binary, ConfigPath: filepath.Join(tmp, "server.json"),
		Inbound: xray.InboundConfig{ListenHost: "127.0.0.1", ApiPort: revisionTCPPort(t)}}, slog.New(slog.DiscardHandler))
	if a.CoreVersion() != "26.3.27" {
		t.Fatal("expected pinned Xray 26.3.27")
	}
	t.Cleanup(func() {
		if a.Stop(context.Background()) != nil {
			t.Error("cannot stop isolated server")
		}
	})
	s := newServerWith(t, a)
	s.cfg.Payload.NodeID = node
	s.cfg.InboundsStorePath = filepath.Join(tmp, "inbounds.json")
	s.revisions = newUserRevisionStore(s.cfg.InboundsStorePath)
	s.cfg.AWGAbsent = func() bool { return true }
	config := dir.serverTLS(t, s)
	in := dto.InboundDto{ID: binding, Protocol: dto.ProtocolXray, Port: 443,
		Config: entryJSON(map[string]string{"subprotocol": "vless", "network": "raw", "security": "none", "inboundId": binding})}
	req := httptest.NewRequest(http.MethodPost, "/applyInbounds", bytes.NewReader(entryJSON(dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{in}})))
	out := httptest.NewRecorder()
	s.routes().ServeHTTP(out, req)
	if out.Code != http.StatusOK || s.accepted[binding] != a || !a.Healthy() {
		t.Fatal("VLESS binding not accepted by live Xray")
	}
	if team {
		checkSharedTeamBridge(t, dir, s, config, a, binary, binding)
	} else {
		checkBridgePersonalTraffic(t, dir, s, config, a, binary, binding, recovery, migrationOwner, migrationForeign)
	}
	dir.signal(t, "done")
}

// Install an unrelated ordinary user on the very same inbound through the
// revision handler. This grant is never replayed, even when Xray restarts.
func bridgeOrdinaryClient(t *testing.T, s *Server, binary, binding string) (*http.Client, string) {
	t.Helper()
	id := uuid.NewString()
	add := dto.AddUserRequest{
		UserID: id, Username: "ordinary", InboundIDs: &[]string{binding},
		Credentials: dto.ProtocolCredentials{XrayUUID: id},
	}
	grant := reconcileRequest{UserID: id, Revision: 1, Add: entryJSON(add)}
	req := httptest.NewRequest(http.MethodPost, "/reconcileUser", bytes.NewReader(entryJSON(grant)))
	out := httptest.NewRecorder()
	s.routes().ServeHTTP(out, req)
	var ack struct {
		OK       bool   `json:"ok"`
		UserID   string `json:"userId"`
		Revision int64  `json:"revision"`
	}
	if out.Code != http.StatusOK || out.Header().Get(awgReceiptHeader) != "1" ||
		json.Unmarshal(out.Body.Bytes(), &ack) != nil || !ack.OK || ack.UserID != id || ack.Revision != grant.Revision {
		t.Fatal("ordinary control grant was not acknowledged")
	}
	client, _ := personalSourceClient(t, binary, personalSourceProfile{
		user: core.User{UserID: id, XrayUUID: id}, binding: binding, host: "127.0.0.1", port: 443,
		network: "raw", security: "none", encryption: "none",
	})
	return client, id
}

func checkBridgePersonalTraffic(t *testing.T, dir personalBridgeDir, s *Server, config *tls.Config, a *xray.Adapter, binary, binding string, recovery bool, migrationOwner, migrationForeign string) {
	// Keep line-specific failures for the runner, which redacts test output.
	const marker = "personal-delivery-proof/"
	var hits atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, marker+host)
	}))
	defer target.Close()
	if target.Listener.Addr().(*net.TCPAddr).IP.String() != "127.0.0.1" {
		t.Fatal("expected IPv4 loopback marker")
	}
	allow := func(client *http.Client, source, phase string) {
		t.Helper()
		for until := time.Now().Add(5 * time.Second); ; time.Sleep(25 * time.Millisecond) {
			res, err := client.Get(target.URL)
			if err != nil {
				if time.Now().After(until) {
					t.Fatalf("%s: HTTP marker unavailable", phase)
				}
				continue
			}
			body, err := io.ReadAll(io.LimitReader(res.Body, 128))
			closeErr := res.Body.Close()
			if err != nil || closeErr != nil || res.StatusCode != http.StatusOK || string(body) != marker+source {
				t.Fatalf("%s: unexpected HTTP marker or address", phase)
			}
			return
		}
	}
	const ordinaryIP = "127.0.0.1"
	ordinary, ordinaryID := bridgeOrdinaryClient(t, s, binary, binding)
	allow(ordinary, ordinaryIP, "ordinary before personal grant")

	var stream atomic.Pointer[bridgeStream]
	ab := os.Getenv("ICESLAB_E4_AWG_AB") == "1"
	var exit *abEntryHTTP
	var resumeExit, finishExit func()
	var crashExit func(func(string))
	if ab {
		if os.Getenv("ICESLAB_AWG_FENCE_LAB") != "1" || os.Getenv("ICESLAB_E4_AWG_PAIRED") != "1" {
			t.Fatal("missing isolated exit")
		}
		exit = &abEntryHTTP{}
	}
	last := dir.serve(t, s, config, &stream, exit, migrationOwner)
	dir.signal(t, "ready")
	if ab {
		d := personalBridgeDir(os.Getenv("ICESLAB_E4_AWG_BRIDGE_DIR"))
		resumeExit, crashExit, finishExit = exerciseABPauseFence(t, d, s.cfg, exit, true, func() {
			if !a.Healthy() {
				t.Fatal("Xray stopped on exit")
			}
		})
	}
	initialURI := "client.uri"
	if ab {
		initialURI = "pause.uri"
	}
	dir.wait(t, initialURI, 55*time.Second)
	profile := dir.profileAt(t, binding, initialURI, 443)
	if migrationOwner != "" {
		if migrationOwner == profile.user.XrayUUID || migrationForeign == migrationOwner ||
			migrationForeign == profile.user.XrayUUID || migrationForeign == ordinaryID {
			t.Fatal("migration owner, issued credential and foreign credential must be distinct")
		}
		profile.user.UserID = migrationOwner
	}
	grant := last.Load()
	if grant == nil || grant.UserID == ordinaryID || grant.XrayUUID == ordinaryID || grant.Revision <= 0 || grant.UserID != profile.user.UserID || grant.BindingID != binding || grant.XrayUUID != profile.user.XrayUUID ||
		grant.LocalIP != profile.localIP || grant.ExpiresAt <= time.Now().UnixMilli() {
		t.Fatal("issued profile has no matching live personal delivery")
	}
	var migrationLease *activePersonalSource
	if migrationOwner != "" {
		migrationLease = s.personalSource.current(migrationOwner)
		if migrationLease == nil || migrationLease.user.UserID != migrationOwner ||
			migrationLease.user.XrayUUID != profile.user.XrayUUID || migrationLease.revision != grant.Revision ||
			migrationLease.deadline.UnixMilli() != grant.ExpiresAt {
			t.Fatal("active grant does not match the migration owner and issued VLESS credential")
		}
	}
	client, ready := personalSourceClient(t, binary, profile)
	allow(client, bridgePersonalIP, "personal grant")
	allow(ordinary, ordinaryIP, "ordinary alongside personal grant")
	if migrationOwner != "" {
		for _, probe := range []struct{ credential, label string }{
			{migrationOwner, "owner UUID as VLESS credential"},
			{migrationForeign, "foreign VLESS credential"},
		} {
			wrongProfile := profile
			wrongProfile.user.XrayUUID = probe.credential
			wrong, wrongReady := personalSourceClient(t, binary, wrongProfile)
			allow(client, bridgePersonalIP, "personal before "+probe.label)
			allow(ordinary, ordinaryIP, "ordinary before "+probe.label)

			var connected atomic.Bool
			trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }}
			req, err := http.NewRequestWithContext(httptrace.WithClientTrace(t.Context(), trace), http.MethodGet, target.URL, nil)
			if err != nil {
				t.Fatal("cannot prepare migration credential probe")
			}
			before := hits.Load()
			response, probeErr := wrong.Do(req)
			if response != nil {
				if response.Body.Close() != nil {
					t.Error("cannot close unexpected migration probe response")
				}
				t.Fatalf("%s reached HTTP", probe.label)
			}
			if hits.Load() != before {
				t.Fatalf("%s reached the marker", probe.label)
			}
			allow(client, bridgePersonalIP, "personal after "+probe.label)
			allow(ordinary, ordinaryIP, "ordinary after "+probe.label)
			if !u2Denied(probeErr, connected.Load(), wrongReady() && a.Healthy()) || hits.Load() != before+2 {
				t.Fatalf("%s did not prove rejection on the live VLESS binding", probe.label)
			}
		}
		if last.Load() != grant || time.Now().UnixMilli() >= grant.ExpiresAt {
			t.Fatal("migration credential probes did not complete during the original grant")
		}
	}
	if _, err := os.Lstat(filepath.Join(string(dir), "revoked")); !os.IsNotExist(err) {
		t.Fatal("premature revocation signal")
	}
	held := openBridgeStreamWithContinuity(t, client, bridgePersonalIP, migrationOwner != "")
	stream.Store(held)
	if migrationOwner != "" {
		dir.signal(t, "migration.identity.checked")
	}
	if ab {
		dir.signal(t, "pause.connected")
	} else {
		dir.signal(t, "connected")
	}
	if migrationOwner != "" {
		dir.wait(t, "migration.aborted", min(55*time.Second, time.Until(migrationLease.deadline)))
		requireOriginalGrant := func() {
			if last.Load() != grant || s.personalSource.current(migrationOwner) != migrationLease ||
				held.probing.Load() || !time.Now().Before(migrationLease.deadline) {
				t.Fatal("aborted migration changed or expired the original grant")
			}
		}
		requireOriginalGrant()
		held.CheckContinuity(t, "the aborted migration")
		allow(client, bridgePersonalIP, "fresh personal connection after aborted migration")
		allow(ordinary, ordinaryIP, "ordinary after aborted migration")
		requireOriginalGrant()
		dir.signal(t, "migration.abort.checked")
	}
	live := func() {
		if !ready() || !a.Healthy() {
			t.Fatal("client or server stopped before withdrawal check")
		}
		conn, err := net.DialTimeout("tcp4", "127.0.0.1:443", time.Second)
		if err != nil || conn.Close() != nil {
			t.Fatal("VLESS listener unavailable after withdrawal")
		}
	}
	deny := func() {
		live()
		before := hits.Load()
		if migrationOwner != "" {
			var connected atomic.Bool
			trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
				if !info.Reused {
					connected.Store(true)
				}
			}}
			req, err := http.NewRequestWithContext(httptrace.WithClientTrace(t.Context(), trace), http.MethodGet, target.URL, nil)
			if err != nil {
				t.Fatal("cannot prepare revoked migration profile probe")
			}
			res, probeErr := client.Do(req)
			if res != nil {
				if res.Body.Close() != nil {
					t.Error("cannot close unexpected migration probe response")
				}
				t.Fatal("revoked migration profile received an HTTP response")
			}
			if hits.Load() != before {
				t.Fatal("revoked migration profile reached the HTTP marker")
			}
			live()
			allow(ordinary, ordinaryIP, "ordinary after revoked migration probe")
			if !u2Denied(probeErr, connected.Load(), hits.Load() == before+1) {
				t.Fatal("revoked migration profile did not prove rejection on the live VLESS binding")
			}
			return
		}
		res, err := client.Get(target.URL)
		if err == nil {
			_ = res.Body.Close()
			t.Fatal("revoked profile received an HTTP response")
		}
		live()
		if hits.Load() != before {
			t.Fatal("revoked profile reached the HTTP marker")
		}
	}
	checkWithdrawal := func(signal string, active *personalBridgeCommand) *personalBridgeCommand {
		dir.wait(t, signal, 55*time.Second)
		withdrawal := last.Load()
		if withdrawal == nil || withdrawal.UserID != active.UserID || withdrawal.Revision <= active.Revision ||
			withdrawal.ExpiresAt != 0 || time.Now().UnixMilli() >= active.ExpiresAt {
			t.Fatalf("%s: missing newer withdrawal before grant expiry", signal)
		}
		if migrationOwner != "" && (withdrawal.UserID != migrationOwner || withdrawal.withdrawnXrayUUID != profile.user.XrayUUID) {
			t.Fatal("withdrawal does not match the migration owner and issued VLESS credential")
		}
		stream.Load().CheckClosed(t, withdrawal.ackAt, withdrawal.deadline)
		// The new process can be running before its inbound accepts connections.
		// Require a working neighbor before either negative probe.
		allow(ordinary, ordinaryIP, "ordinary ready after "+signal)
		deny()
		allow(ordinary, ordinaryIP, "ordinary after "+signal)
		deny()
		if last.Load() != withdrawal || !time.Now().Before(withdrawal.deadline) || time.Now().UnixMilli() >= active.ExpiresAt {
			t.Fatalf("%s: withdrawal did not isolate the old profile during its grant", signal)
		}
		return withdrawal
	}

	if ab {
		withdrawal := checkWithdrawal("paused", grant)
		dir.signal(t, "paused.checked")
		resumeExit()
		dir.wait(t, "client.uri", 55*time.Second)
		resumed := last.Load()
		if !bytes.Equal(dir.read(t, "client.uri"), dir.read(t, "pause.uri")) || resumed == nil || resumed.UserID != grant.UserID || resumed.BindingID != grant.BindingID || resumed.XrayUUID != grant.XrayUUID || resumed.LocalIP != grant.LocalIP || resumed.Revision <= withdrawal.Revision || resumed.ExpiresAt <= time.Now().UnixMilli() {
			t.Fatal("wrong resumed A/B profile")
		}
		live()
		allow(client, bridgePersonalIP, "same profile after resume")
		allow(ordinary, ordinaryIP, "ordinary after resume")
		stream.Store(openBridgeStream(t, client, bridgePersonalIP))
		grant = resumed
		dir.signal(t, "connected")
	}
	afterPairedWithdrawal := pairedExitObserver(t, dir, binary, profile, client, ordinary, crashExit)
	if recovery {
		withdrawal := checkWithdrawal("isolated", grant)
		dir.signal(t, "isolated.checked")
		dir.wait(t, "recovered", 55*time.Second)
		recovered := last.Load()
		if recovered == nil || recovered.UserID != grant.UserID || recovered.XrayUUID != grant.XrayUUID ||
			recovered.BindingID != grant.BindingID || recovered.Revision <= withdrawal.Revision ||
			recovered.LocalIP != bridgeRecoveryIP || recovered.ExpiresAt <= time.Now().UnixMilli() {
			t.Fatal("missing newer recovery grant for the same VLESS profile")
		}
		// Exercise a new connection through the already-issued profile.
		live()
		allow(client, bridgeRecoveryIP, "personal after recovery")
		allow(ordinary, ordinaryIP, "ordinary after recovery")
		stream.Store(openBridgeStream(t, client, bridgeRecoveryIP))
		dir.signal(t, "recovered.checked")
		grant = recovered
	}
	checkWithdrawal("revoked", grant)
	if ab {
		finishExit()
	}
	afterPairedWithdrawal()
}
