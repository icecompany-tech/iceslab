//go:build linux && iceslab_rotation_lab

package server

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/amneziawg"
)

// The test uses a userspace engine, not a DKMS installation. Only the
// installation probe differs. All peer writes and readbacks go via Adapter.
type rotationTUN struct{ *amneziawg.Adapter }

func (a rotationTUN) Installed() bool { return a.Healthy() }

func TestE4AccountRotationAgent(t *testing.T) {
	dir := os.Getenv("ICESLAB_ROTATION_LAB")
	st, err := os.Lstat(dir)
	ns, e := os.Readlink("/proc/self/ns/net")
	ifaces, iferr := net.Interfaces()
	parent := os.Getenv("ICESLAB_ROTATION_PARENT")
	if os.Geteuid() == 0 || !regexp.MustCompile(`^/tmp/iceslab-rotation\.[a-zA-Z0-9]{8}$`).MatchString(dir) || err != nil || !st.IsDir() || st.Mode().Perm() != 0700 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || e != nil || ns == parent || parent == "" || iferr != nil || len(ifaces) != 1 || ifaces[0].Name != "lo" {
		t.Fatal("isolated rotation runner only")
	}
	trace := os.NewFile(3, "receipt")
	defer trace.Close()
	enc := json.NewEncoder(trace)
	var setup struct {
		CA, Cert, Key, Client []byte
		Geometry              json.RawMessage
		Servers               [2]string
		Bindings              [4]string
	}
	if json.NewDecoder(os.Stdin).Decode(&setup) != nil {
		t.Fatal("node inputs")
	}
	pair, err := tls.X509KeyPair(setup.Cert, setup.Key)
	pool := x509.NewCertPool()
	leaf, _ := pem.Decode(setup.Client)
	if err != nil || !pool.AppendCertsFromPEM(setup.CA) || leaf == nil {
		t.Fatal("test TLS")
	}
	cli := filepath.Join(dir, "cli")
	work := t.TempDir()
	t.Setenv("ICESLAB_ROTATION_CONF", work)
	adapter := &rotationTUN{amneziawg.New(amneziawg.Config{Inbound: amneziawg.InboundConfig{Interface: "awg0"}, ConfigPath: filepath.Join(work, "awg0.conf"), AwgBin: cli, AwgQuickBin: cli}, slog.New(slog.DiscardHandler))}
	if os.WriteFile(filepath.Join(dir, "geometry.tmp"), setup.Geometry, 0600) != nil || os.Rename(filepath.Join(dir, "geometry.tmp"), filepath.Join(dir, "geometry.json")) != nil {
		t.Fatal("geometry")
	}
	for i, subnet := range []string{"10.66.0.0/24", "10.67.0.0/24"} {
		wire := map[string]any{"inboundId": setup.Bindings[i], "serverPrivateKey": setup.Servers[i], "subnet": subnet}
		if i == 0 {
			wire["obfuscation"] = json.RawMessage(`{"jc":4,"jmin":40,"jmax":70,"s1":72,"s2":56,"s3":32,"s4":16,"h1":100,"h2":200,"h3":300,"h4":400}`)
		} else {
			wire["awgProtocol"] = 3
			wire["geometry3"] = setup.Geometry
		}
		data, err := json.Marshal(wire)
		if err != nil || adapter.ApplyInbound(51820+i, data) != nil {
			t.Fatalf("configure generation %d", i)
		}
	}
	x := &scopedAdapter{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}
	s := newRevisionServer(t, filepath.Join(work, "inbounds.json"), adapter, x)
	s.accepted = map[string]core.CoreAdapter{setup.Bindings[0]: adapter, setup.Bindings[1]: adapter, setup.Bindings[2]: x, setup.Bindings[3]: x}
	s.owners = s.accepted
	routes := s.routes()
	var mu sync.Mutex
	var lastA []byte
	var lastPath string
	calls := 0
	partial := os.Getenv("ICESLAB_ROTATION_PARTIAL") == "1"
	refused := false
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		path := "/v2/reconcileUser"
		if calls == 4 {
			path = "/reconcileUser"
		}
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || !bytes.Equal(r.TLS.PeerCertificates[0].Raw, leaf.Bytes) || r.Method != "POST" || r.URL.RequestURI() != path {
			t.Error("unexpected agent request")
			w.WriteHeader(403)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 65537))
		if err != nil || len(body) > 65536 {
			t.Error("invalid body")
			w.WriteHeader(400)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		rr := httptest.NewRecorder()
		routes.ServeHTTP(rr, r)
		var command reconcileRequest
		if json.Unmarshal(body, &command) != nil {
			t.Error("unreadable node command")
			w.WriteHeader(400)
			return
		}
		stored, readErr := s.revisions.load(command.UserID)
		failed := partial && !refused && calls == 2
		if readErr != nil || stored.Revision != command.Revision || stored.Digest == "" || (stored.AppliedBy == "") != failed {
			t.Error("node ledger does not match response")
			w.WriteHeader(503)
			return
		}
		if failed {
			if rr.Code != 503 || !bytes.Contains(rr.Body.Bytes(), []byte("ADAPTER_FAILED")) || rr.Header().Get("X-IceSlab-AWG-Check") != "" {
				t.Error("partial sync did not fail closed")
				w.WriteHeader(503)
				return
			}
			refused = true
		} else if rr.Code != 200 || rr.Header().Get("X-IceSlab-AWG-Check") != "1" {
			t.Errorf("missing agent receipt HTTP %d", rr.Code)
			w.WriteHeader(503)
			return
		}
		if !failed {
			calls++
		}

		if calls >= 3 || failed {
			stale := httptest.NewRecorder()
			routes.ServeHTTP(stale, httptest.NewRequest("POST", lastPath, bytes.NewReader(lastA)))
			if stale.Code != 409 || !bytes.Contains(stale.Body.Bytes(), []byte("STALE_REVISION")) || stale.Header().Get("X-IceSlab-AWG-Check") != "" {
				t.Error("superseded command not refused")
				w.WriteHeader(503)
				return
			}
		}
		if calls != 2 || failed {
			lastA, lastPath = body, path
		}
		if enc.Encode(json.RawMessage(body)) != nil {
			t.Error("observe agent command")
			w.WriteHeader(503)
			return
		}
		for k, v := range rr.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rr.Code)
		_, _ = w.Write(rr.Body.Bytes())
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{pair}, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	if enc.Encode(server.Listener.Addr().String()) != nil {
		server.Close()
		t.Fatal("agent ready")
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	server.Close()
	mu.Lock()
	defer mu.Unlock()
	if calls != 6 || partial != refused {
		t.Fatalf("agent calls %d", calls)
	}
}
