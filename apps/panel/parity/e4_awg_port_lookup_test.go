package parity_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	panelapp "github.com/icecompany-tech/iceslab/apps/panel/internal/app"
)

// The only shared lookup material is the public panel pin. A fresh
// connection from the exit must authenticate for each socket observation.
func servePortLookup(t *testing.T, f productAccessOperator, pki greR2PKI, node uuid.UUID) func() {
	t.Helper()
	dir := validateE4BridgeDir(t, os.Getenv("ICESLAB_E4_PORT_BRIDGE"))
	real, e := filepath.EvalSymlinks(dir)
	if e != nil || real != dir || !regexp.MustCompile("^/tmp/iceslab-t15-[a-zA-Z0-9]{8}/bridge$").MatchString(dir) {
		t.Fatal("invalid reverse bridge")
	}
	waitE4BridgeMarkerEvery(t, filepath.Join(dir, "lab-ready"), 10*time.Millisecond)
	cert := greR2IssueCertificate(t, &pki.ca, x509.ExtKeyUsageServerAuth)
	pair, e := tls.X509KeyPair([]byte(cert.certPEM), []byte(cert.keyPEM))
	if e != nil {
		t.Fatal("reverse server pair")
	}
	pool := x509.NewCertPool()
	pool.AddCert(pki.ca.cert)
	cfg := &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS13, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert}
	path := filepath.Join(dir, "lookup.sock")
	ln, e := net.Listen("unix", path)
	if e != nil {
		t.Fatal("reverse listener")
	}
	if os.Chmod(path, 0600) != nil {
		ln.Close()
		t.Fatal("reverse socket permissions")
	}
	pin := sha256.Sum256(cert.cert.Raw)
	writeE4BridgeFile(t, filepath.Join(dir, "lookup.sha"), hex.EncodeToString(pin[:]))
	var mu sync.Mutex
	type observations struct {
		prepared, armed, withdrawing, denied, disconnected int
		transport                                          string
	}
	calls := map[uuid.UUID]*observations{}
	seen := map[uuid.UUID]bool{}
	// This CA-valid client has no exit pin. Exercise the real listener while
	// an otherwise identical lookup is known to succeed.
	foreign, e := tls.X509KeyPair([]byte(pki.panel.certPEM), []byte(pki.panel.keyPEM))
	if e != nil {
		t.Fatal("control certificate")
	}
	other := http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{RootCAs: pool, Certificates: []tls.Certificate{foreign}, MinVersion: tls.VersionTLS13, ServerName: "127.0.0.1"},
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		}}
	checkCLI, finishCLI := startPortLookupCLI(t, f.ctx, dir, pki, f.lookupCLI)
	var once sync.Once
	var unpinned int
	handler := panelapp.AWGPortLookupHandler{Pool: f.pool}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, e := io.ReadAll(io.LimitReader(r.Body, 513))
		var q struct {
			Node, Generation, Reservation, Nonce uuid.UUID
			Version                              int64
		}
		if e != nil || json.Unmarshal(body, &q) != nil || q.Node != node || q.Nonce == uuid.Nil || q.Version != 2 {
			t.Error("wrong lookup identity")
			w.WriteHeader(400)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, r)
		var phase, transport string
		var pinned bool
		if f.pool.QueryRow(r.Context(), `SELECT r.phase,r.transport,EXISTS(SELECT FROM panel.awg_port_anchors a WHERE a.installation_id=r.installation_id)
 FROM panel.awg_port_reservations r WHERE r.id=$1 AND r.exit_generation=$2 AND r.exit_node_id=$3`, q.Reservation, q.Generation, node).Scan(&phase, &transport, &pinned) != nil {
			t.Error("missing reservation observation")
			w.WriteHeader(409)
			return
		}
		foreignLeaf := r.TLS.PeerCertificates[0].Equal(pki.panel.cert)
		if !foreignLeaf && out.Code == 200 {
			once.Do(func() {
				if checkCLI(r.Context(), body, q.Nonce) != nil {
					t.Error("CLI accepted unpinned certificate or unavailable")
				}
				raw := bytes.Replace(body, []byte(q.Nonce.String()), []byte(uuid.NewString()), 1)
				req, err := http.NewRequestWithContext(r.Context(), "POST", "https://127.0.0.1/v1/awg/ports/lookup", bytes.NewReader(raw))
				if err != nil {
					t.Error("unpinned request")
					return
				}
				req.Header.Set("Content-Type", "application/json")
				res, err := other.RoundTrip(req)
				if err != nil {
					t.Error("control did not reach listener")
					return
				}
				defer res.Body.Close()
				if b, err := io.ReadAll(io.LimitReader(res.Body, 1)); err != nil || len(b) != 0 || res.StatusCode != 409 {
					t.Error("unpinned exit accepted")
				}
			})
		}
		mu.Lock()
		defer mu.Unlock()
		if seen[q.Nonce] {
			t.Error("duplicate observation nonce")
		}
		seen[q.Nonce] = true
		x := calls[q.Reservation]
		if x == nil {
			x = &observations{transport: transport}
			calls[q.Reservation] = x
		}
		switch {
		case foreignLeaf:
			if phase != "applying" || out.Code != 409 || out.Body.Len() != 0 {
				t.Error("exit pin not enforced")
			}
			unpinned++
		case out.Code == 409 && phase == "withdrawing" && out.Body.Len() == 0:
			x.withdrawing++
		case sessionLossLab() && out.Code == 409 && phase == "applying" && pinned && out.Body.Len() == 0:
			x.disconnected++
		case out.Code == 200 && phase == "applying" && pinned:
			x.armed++
		case out.Code == 200 && phase == "applying":
			x.prepared++
		case out.Code == 409 && phase == "released" && out.Body.Len() == 0:
			x.denied++
		default:
			t.Errorf("unexpected reverse response %d in phase %s", out.Code, phase)
		}
		for k, v := range out.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(out.Code)
		_, _ = w.Write(out.Body.Bytes())
	})
	srv := http.Server{Handler: h, ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(tls.NewListener(ln, cfg)) }()
	return func() {
		defer finishCLI()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if srv.Shutdown(ctx) != nil || <-done != http.ErrServerClosed {
			t.Error("reverse shutdown")
		}
		if t.Failed() {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		verified := map[string]int{}
		openings, outages := 0, 0
		beforeLoss := affirmativeBeforeLoss(t)
		for _, x := range calls {
			openings += x.armed
			if sessionLossLab() && (beforeLoss == 4 && x.armed == 4 || beforeLoss == 6 && !openLossLab() && x.armed == 6 && x.denied == 0 && x.withdrawing == 1) {
				if x.transport != outageTransport() || x.prepared != 4 || x.disconnected != 0 || x.withdrawing != 1 || x.denied != 0 {
					t.Fatal("invalid precommit observations")
				}
				outages++
				continue
			}
			if sessionLossLab() && x.disconnected == 1 && beforeLoss != 4 && (beforeLoss != 6 || openLossLab()) {
				if x.transport != outageTransport() || x.prepared != 4 || x.armed != beforeLoss || x.withdrawing != 1 || x.denied != 0 {
					t.Fatal("invalid session loss observations")
				}
				outages++
				continue
			}
			if x.disconnected != 0 {
				t.Fatal("repeated session loss")
			}
			if x.transport == "tcp" && x.armed == 1 && x.withdrawing == 1 && x.denied == 0 {
				outages++
				if x.prepared != 4 {
					t.Fatal("outage before all preparations")
				}
				continue
			}
			if x.prepared != 4 || (x.armed != 0 && x.armed != 7) || x.denied > 1 || x.withdrawing != x.denied {
				t.Fatal("missing or repeated authority checks")
			}
			if x.denied == 1 && x.armed == 7 {
				verified[x.transport]++
			}
		}
		// Four ARM, two COMMIT and one OPEN check run while still closed.
		// Only the reference observes the offline command.
		expected := 3*7 + 1
		if sessionLossLab() {
			expected = 3*7 + beforeLoss
		}
		total := 52 + beforeLoss
		if beforeLoss == 4 || beforeLoss == 6 && !openLossLab() {
			total--
		} // No further lookup after the closed response.
		if openings != expected || outages != 1 || unpinned != 1 || len(seen) != total || verified["tcp"] != 1 || verified["udp"] != 1 || len(calls) != 6 {
			t.Fatalf("incomplete independent lookups, reservations=%d", len(calls))
		}
		writeE4BridgeMarker(t, filepath.Join(dir, "lookup.checked"))
	}
}
