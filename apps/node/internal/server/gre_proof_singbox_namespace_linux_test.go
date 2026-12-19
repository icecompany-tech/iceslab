package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/chain"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
	wire "github.com/icecompany-tech/iceslab/apps/node/internal/grewire"
	"github.com/icecompany-tech/iceslab/apps/node/internal/payload"
)

// The caller creates a disposable namespace with only the synthetic veth
// topology and a GRE/sing-box peer. Refuse to proceed in the host namespace.
func TestGREProofSingBoxNamespace(t *testing.T) {
	if os.Getenv("ICESLAB_GRE_PROOF_SS2022_NS_TEST") != "1" {
		t.Skip("requires a disposable two-namespace GRE runner with a pinned sing-box")
	}
	checkGREProofNamespace(t)
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	stateDir := t.TempDir()
	if err := os.Chmod(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	binary := os.Getenv("SINGBOX_BIN")
	startup, err := DetectGREStartup(ctx, stateDir, binary)
	if err != nil || startup == nil {
		t.Fatalf("production GRE startup failed: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	manager := chain.New(chain.Config{BinaryPath: binary, ConfigPath: filepath.Join(stateDir, "chain.json"), Logger: logger, Lifetime: ctx})
	ca := greLoopbackMakeCert(t, nil, 0)
	agentCert := greLoopbackMakeCert(t, &ca, x509.ExtKeyUsageServerAuth)
	panelCert := greLoopbackMakeCert(t, &ca, x509.ExtKeyUsageClientAuth)
	panelPin := sha256.Sum256(panelCert.cert.Raw)
	nodeID := uuid.New()
	s, err := New(Config{Logger: logger, Payload: &payload.Payload{NodeID: nodeID.String(), PanelClientFingerprint: hex.EncodeToString(panelPin[:])},
		Chain: manager, GRE: startup})
	if err != nil {
		t.Fatal(err)
	}
	call := greProofNamespaceClient(t, ctx, s, ca, agentCert, panelCert)
	var health dto.HealthcheckResponse
	if err := json.Unmarshal(call(http.MethodGet, "/healthz", nil, http.StatusOK), &health); err != nil || !health.GRETunnelV1 || !health.GREApplyV1 || !health.GRERenewalV1 {
		t.Fatal("startup did not advertise both verified GRE capabilities")
	}

	var boot wire.GREGeneration
	if err := json.Unmarshal(call(http.MethodGet, wire.GREGenerationPath, nil, http.StatusOK), &boot); err != nil || boot.NodeID != nodeID || boot.Generation == uuid.Nil {
		t.Fatal("invalid agent generation")
	}
	id := wire.GREIdentity{NodeID: nodeID, Generation: boot.Generation, PeerNodeID: uuid.New(), PeerGeneration: uuid.New(), LinkID: uuid.New(), AttemptID: uuid.New(), Revision: "1"}
	material := wire.ChainGRETunnel{LinkID: id.LinkID.String(), Revision: id.Revision, Iface: "gre-l3", LocalOuter: "198.18.0.1", RemoteOuter: "198.18.0.2",
		LocalInnerCIDR: "172.23.197.1/32", RemoteInner: "172.23.197.2", MTU: 1400}
	mirrored := material
	mirrored.LocalOuter, mirrored.RemoteOuter = material.RemoteOuter, material.LocalOuter
	mirrored.LocalInnerCIDR, mirrored.RemoteInner = "172.23.197.2/32", "172.23.197.1"
	deadline := time.Now().UTC().Truncate(time.Second).Add(18 * time.Second)
	intent := wire.GREAdmittedIntent{GREIdentity: id, Material: material, ValidUntil: deadline}
	proof := wire.GREProofBundle{NodeID: nodeID, Generation: boot.Generation}
	registered := proof
	registered.Intents = []wire.GREIntentProof{{Intent: intent}}
	call(http.MethodPost, wire.GREProofPath, greSmokeJSON(t, registered), http.StatusNoContent)
	call(http.MethodPost, wire.GREIntentPath, greSmokeJSON(t, intent), http.StatusNoContent)
	peerACK := func(phase wire.GREPhase) wire.GREACK {
		return wire.GREACK{GREIdentity: greOtherEnd(id), Phase: phase, ExpiresAt: &deadline}
	}
	for i, command := range []wire.GREPhase{wire.GREPrepare, wire.GREProbe, wire.GREActivate} {
		if i > 0 {
			evidence := proof
			evidence.Peers = []wire.GREPeerProof{{Target: id, ACK: peerACK([]wire.GREPhase{wire.GREPrepared, wire.GREProbed}[i-1]), Material: mirrored}}
			call(http.MethodPost, wire.GREProofPath, greSmokeJSON(t, evidence), http.StatusNoContent)
		}
		call(http.MethodPost, wire.GREControlPath, greSmokeJSON(t, wire.GRECommand{GREIdentity: id, Command: command}), http.StatusOK)
	}
	request := dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{}, Chain: &dto.NodeChain{Engine: chain.Engine,
		Config: json.RawMessage(greEntryDrawing), GRETunnels: []dto.ChainGRETunnel{dto.ChainGRETunnel(material)}}}
	valid := greSmokeJSON(t, request)
	call(http.MethodPost, "/applyInbounds", valid, http.StatusConflict)
	// Applying Direct with the admitted GRE proof must fail before it can run.
	unsafe := bytes.Replace(valid, []byte(`"type":"shadowsocks","tag":"gre-peer"`), []byte(`"type":"direct","tag":"gre-peer"`), 1)
	if bytes.Equal(unsafe, valid) {
		t.Fatal("failed to build Direct negative control")
	}
	admit := func(body []byte) {
		digest := sha256.Sum256(body)
		evidence := proof
		evidence.Drawing = &wire.GREDrawingProof{SHA256: hex.EncodeToString(digest[:]), ValidUntil: deadline,
			Links: []wire.GREDrawingLinkProof{{Target: id, Peer: peerACK(wire.GREActivated)}}}
		call(http.MethodPost, wire.GREProofPath, greSmokeJSON(t, evidence), http.StatusNoContent)
	}
	admit(valid)
	call(http.MethodPost, "/applyInbounds", unsafe, http.StatusConflict)
	call(http.MethodPost, "/applyInbounds", valid, http.StatusOK)

	socks := &url.URL{Scheme: "socks5", Host: "127.0.0.1:26001", User: url.UserPassword("synthetic", "synthetic")}
	viaGRE := &http.Client{Timeout: time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(socks), DisableKeepAlives: true}}
	direct := &http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	probe := func(client *http.Client, target string) bool {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := client.Do(req)
		if err != nil {
			return false
		}
		defer res.Body.Close()
		b, err := io.ReadAll(io.LimitReader(res.Body, 32))
		return err == nil && res.StatusCode == http.StatusOK && string(b) == "synthetic-gre-peer"
	}
	const destination = "http://172.23.197.2:39091/"
	const unrelated = "http://198.18.0.2:39091/"
	var throughGRE bool
	for until := time.Now().Add(4 * time.Second); time.Now().Before(until) && !throughGRE; {
		throughGRE = probe(viaGRE, destination)
		if !throughGRE {
			time.Sleep(50 * time.Millisecond)
		}
	}
	if !throughGRE || !time.Now().Before(deadline) || !probe(direct, unrelated) {
		t.Fatal("expected GRE flow and the unrelated outer flow before expiry")
	}
	startGREProofRenewalPeer(t, ctx)
	stream := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(socks)}}
	t.Cleanup(stream.CloseIdleConnections)
	var held net.Conn
	readStream := func(reuse bool) {
		t.Helper()
		observation := make(chan httptrace.GotConnInfo, 2)
		trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
			select {
			case observation <- info:
			default:
			}
		}}
		req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodGet, "http://172.23.197.2:39092/", nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := stream.Do(req)
		if err != nil {
			t.Fatal("established GRE stream failed across renewal")
		}
		defer res.Body.Close()
		body, err := io.ReadAll(io.LimitReader(res.Body, 32))
		if len(observation) != 1 {
			t.Fatal("renewal retried the request on a different TCP connection")
		}
		info := <-observation
		if err != nil || res.StatusCode != http.StatusOK || string(body) != "synthetic-gre-stream" || reuse && (!info.Reused || info.Conn != held) {
			t.Fatal("renewal did not preserve the authenticated TCP stream")
		}
		held = info.Conn
	}
	readStream(false)
	newID := id
	newID.Revision, newID.AttemptID = "2", uuid.New()
	newMaterial := material
	newMaterial.Revision = newID.Revision
	newMirror := mirrored
	newMirror.Revision = newID.Revision
	newDeadline := deadline.Add(7 * time.Second)
	newIntent := wire.GREAdmittedIntent{GREIdentity: newID, Material: newMaterial, ValidUntil: newDeadline,
		Predecessor: &wire.GREPredecessor{Revision: id.Revision, AttemptID: id.AttemptID}}
	registration := proof
	registration.Intents = []wire.GREIntentProof{{Intent: newIntent}}
	call(http.MethodPost, wire.GREProofPath, greSmokeJSON(t, registration), http.StatusNoContent)
	call(http.MethodPost, wire.GREIntentPath, greSmokeJSON(t, newIntent), http.StatusNoContent)
	newPeer := func(phase wire.GREPhase) wire.GREACK {
		return wire.GREACK{GREIdentity: greOtherEnd(newID), Phase: phase, ExpiresAt: &newDeadline}
	}
	for i, command := range []wire.GREPhase{wire.GREPrepare, wire.GREProbe, wire.GREActivate} {
		if i > 0 {
			evidence := proof
			evidence.Peers = []wire.GREPeerProof{{Target: newID, ACK: newPeer([]wire.GREPhase{wire.GREPrepared, wire.GREProbed}[i-1]), Material: newMirror}}
			call(http.MethodPost, wire.GREProofPath, greSmokeJSON(t, evidence), http.StatusNoContent)
		}
		call(http.MethodPost, wire.GREControlPath, greSmokeJSON(t, wire.GRECommand{GREIdentity: newID, Command: command}), http.StatusOK)
		readStream(true)
	}
	call(http.MethodPost, wire.GREControlPath, greSmokeJSON(t, wire.GRECommand{GREIdentity: id, Command: wire.GREActivate}), http.StatusConflict)
	call(http.MethodPost, "/applyInbounds", valid, http.StatusConflict)
	request.Chain.GRETunnels = []dto.ChainGRETunnel{dto.ChainGRETunnel(newMaterial)}
	newBody := greSmokeJSON(t, request)
	newDigest := sha256.Sum256(newBody)
	evidence := proof
	evidence.Drawing = &wire.GREDrawingProof{SHA256: hex.EncodeToString(newDigest[:]), ValidUntil: newDeadline,
		Links: []wire.GREDrawingLinkProof{{Target: newID, Peer: newPeer(wire.GREActivated)}}}
	call(http.MethodPost, wire.GREProofPath, greSmokeJSON(t, evidence), http.StatusNoContent)
	call(http.MethodPost, "/applyInbounds", newBody, http.StatusOK)
	time.Sleep(time.Until(deadline.Add(100 * time.Millisecond)))
	readStream(true)
	time.Sleep(time.Until(newDeadline.Add(100 * time.Millisecond)))
	if probe(stream, "http://172.23.197.2:39092/") || probe(viaGRE, destination) || !probe(direct, unrelated) {
		t.Fatal("lease expiry must block GRE while preserving the unrelated outer flow")
	}
	call(http.MethodPost, "/applyInbounds", newBody, http.StatusConflict)
}

func startGREProofRenewalPeer(t *testing.T, ctx context.Context) {
	t.Helper()
	self, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(t.TempDir(), "ready")
	peer := exec.CommandContext(ctx, "ip", "netns", "exec", "gp-b", os.Args[0], "-test.run=^TestGREProofRenewalEchoPeer$")
	peer.Env = append(os.Environ(), "ICESLAB_GRE_RENEWAL_ECHO_DIR="+filepath.Dir(ready), "ICESLAB_GRE_RENEWAL_NODE_NS="+self)
	if err := peer.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- peer.Wait() }()
	t.Cleanup(func() {
		_ = peer.Process.Kill()
		<-done
	})
	for until := time.Now().Add(4 * time.Second); time.Now().Before(until); {
		if _, err := os.Stat(ready); err == nil {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("synthetic keepalive peer did not start in its isolated namespace")
}

func TestGREProofRenewalEchoPeer(t *testing.T) {
	dir := os.Getenv("ICESLAB_GRE_RENEWAL_ECHO_DIR")
	if dir == "" || os.Getenv("ICESLAB_GRE_PROOF_SS2022_NS_TEST") != "1" {
		t.Skip("isolated GRE smoke helper")
	}
	self, err := os.Readlink("/proc/self/ns/net")
	init, initErr := os.Readlink("/proc/1/ns/net")
	source := os.Getenv("ICESLAB_GRE_RENEWAL_NODE_NS")
	parent := os.Getenv("ICESLAB_GRE_PARENT_NS")
	validNS := regexp.MustCompile(`^net:\[[1-9][0-9]*\]$`)
	if err != nil || initErr != nil || !validNS.MatchString(source) || !validNS.MatchString(parent) ||
		!validNS.MatchString(self) || source == self || self == init || parent == self || source == parent || source == init {
		t.Fatal("refusing to start the peer outside its isolated namespace")
	}
	l, err := net.Listen("tcp4", "172.23.197.2:39092")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := os.WriteFile(filepath.Join(dir, "ready"), []byte("ready"), 0o600); err != nil {
		t.Fatal(err)
	}
	server := &http.Server{ReadHeaderTimeout: time.Second, IdleTimeout: 35 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "synthetic-gre-stream")
	})}
	_ = server.Serve(l)
}

func greSmokeJSON(t *testing.T, value any) []byte {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func greProofNamespaceClient(t *testing.T, ctx context.Context, s *Server, ca, agent, panel greLoopbackCert) func(string, string, []byte, int) []byte {
	t.Helper()
	pair := func(cert greLoopbackCert) tls.Certificate {
		p, err := tls.X509KeyPair([]byte(cert.certPEM), []byte(cert.keyPEM))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)
	listener := httptest.NewUnstartedServer(s.routes())
	listener.Config.ErrorLog = log.New(io.Discard, "", 0)
	listener.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair(agent)}, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert}
	listener.StartTLS()
	t.Cleanup(listener.Close)
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12,
		RootCAs: roots, Certificates: []tls.Certificate{pair(panel)}, ServerName: "localhost"}}}
	t.Cleanup(client.CloseIdleConnections)
	return func(method, path string, body []byte, status int) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, listener.URL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		result, err := io.ReadAll(io.LimitReader(res.Body, 32<<10))
		if err != nil || res.StatusCode != status {
			t.Fatalf("%s %s status=%d want=%d read error=%v", method, path, res.StatusCode, status, err)
		}
		return result
	}
}

func checkGREProofNamespace(t *testing.T) {
	t.Helper()
	ns, err := os.Readlink("/proc/self/ns/net")
	initNS, initErr := os.Readlink("/proc/1/ns/net")
	parent := os.Getenv("ICESLAB_GRE_PARENT_NS")
	validNS := regexp.MustCompile(`^net:\[[1-9][0-9]*\]$`)
	if err != nil || initErr != nil || !validNS.MatchString(parent) || !validNS.MatchString(ns) || ns == initNS || ns == parent {
		t.Fatal("refusing GRE smoke outside the runner's isolated namespace")
	}
	ip := func(args ...string) []byte {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		b, err := exec.CommandContext(ctx, "ip", args...).Output()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for _, family := range []string{"-4", "-6"} {
		var routes []struct{ Dst string }
		if err := json.Unmarshal(ip("-j", family, "route", "show", "table", "all"), &routes); err != nil {
			t.Fatal("cannot verify namespace routes")
		}
		for _, route := range routes {
			if route.Dst == "" || route.Dst == "default" || route.Dst == "0.0.0.0/0" || route.Dst == "::/0" {
				t.Fatal("namespace has a default route")
			}
		}
	}
	links, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	var veth bool
	for _, l := range links {
		switch l.Name {
		case "lo":
		case "gred0":
			veth = true
		case "gre0", "gretap0", "erspan0", "ip6gre0", "tunl0", "sit0", "ip6tnl0":
			addrs, err := l.Addrs()
			if err != nil || l.Flags&net.FlagUp != 0 || len(addrs) != 0 {
				t.Fatal("fallback tunnel is configured")
			}
		default:
			t.Fatal("unexpected interface in test namespace")
		}
	}
	if !veth || !bytes.Contains(ip("-4", "route", "get", "198.18.0.2"), []byte("dev gred0 src 198.18.0.1")) {
		t.Fatal("synthetic peer route is unavailable")
	}
}
