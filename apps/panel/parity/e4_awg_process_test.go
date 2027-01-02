package parity_test

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/awgowner"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
)

type ownerProcess struct {
	bot    *awgowner.Client
	url    string
	roots  *x509.CertPool
	client *http.Client
}

func (p ownerProcess) connect(t *testing.T, cert *greR2Certificate) *http.Client {
	t.Helper()
	link := &tls.Config{RootCAs: p.roots, MinVersion: tls.VersionTLS13}
	if cert != nil {
		link.Certificates = []tls.Certificate{{Certificate: [][]byte{cert.cert.Raw}, PrivateKey: cert.key}}
	}
	client := &http.Client{
		Timeout: 8 * time.Second, Transport: &http.Transport{TLSClientConfig: link},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func (s ownerSimulator) withProcess(t *testing.T, run func(ownerProcess)) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil || filepath.Base(exe) != "panel.test" {
		t.Fatal("expected isolated bridge executable")
	}
	pair := filepath.Dir(exe)
	for name, value := range map[string]string{"server.crt": s.pki.agent.certPEM, "server.key": s.pki.agent.keyPEM, "ca.crt": s.pki.ca.certPEM, "bot.crt": s.pki.panel.certPEM, "bot.key": s.pki.panel.keyPEM} {
		path := filepath.Join(pair, name)
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			t.Fatal("create private owner TLS fixture")
		}
		_, writeErr := f.WriteString(value)
		if err := f.Close(); err != nil || writeErr != nil {
			t.Fatal("write private owner TLS fixture")
		}
		defer func() {
			if err := os.Remove(path); err != nil {
				t.Error("remove owner service TLS fixture")
			}
		}()
	}
	ln, err := (&net.ListenConfig{}).Listen(s.f.ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal("allocate owner port")
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal("release owner port")
	}
	cmd := exec.CommandContext(s.f.ctx, filepath.Join(filepath.Dir(exe), "iceslab"), "awg-owner")
	cmd.Env = []string{
		"PGUSER=" + os.Getenv("PGUSER"), "PGPASSWORD=" + os.Getenv("PGPASSWORD"),
		"ICESLAB_STAND_DATABASE_URL=" + os.Getenv("ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL"),
		"ICESLAB_AWG_OWNER_LISTEN=" + addr,
		"ICESLAB_AWG_OWNER_CERT_FILE=" + filepath.Join(pair, "server.crt"),
		"ICESLAB_AWG_OWNER_KEY_FILE=" + filepath.Join(pair, "server.key"),
		"ICESLAB_AWG_OWNER_CLIENT_CA_FILE=" + filepath.Join(pair, "ca.crt"),
		"ICESLAB_AWG_OWNER_CLIENT_SHA256=" + hex.EncodeToString(s.endpoint.ClientSHA256[:]),
		"ICESLAB_AWG_OWNER_NODE_ID=" + s.endpoint.Target.NodeID.String(),
		"ICESLAB_AWG_OWNER_PROFILE_ID=" + s.endpoint.ProfileID.String(),
		"ICESLAB_AWG_OWNER_BINDING_ID=" + s.endpoint.Target.BindingID.String(),
		"ICESLAB_AWG_OWNER_HOST=" + s.endpoint.Host.String(),
		"ICESLAB_AWG_OWNER_GENERATION=" + os.Getenv("ICESLAB_E4_AWG_GENERATION"),
	}
	if err := cmd.Start(); err != nil {
		t.Fatal("start awg-owner process")
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	p := ownerProcess{url: "https://" + addr, roots: x509.NewCertPool()}
	p.roots.AddCert(s.pki.ca.cert)
	p.client = p.connect(t, &s.pki.panel)
	defer func() {
		p.client.CloseIdleConnections()
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case err := <-done:
			if err != nil {
				t.Error("owner process exited unsuccessfully")
			}
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-done
			t.Error("owner process failed to drain")
		}
	}()
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		d := net.Dialer{Timeout: 100 * time.Millisecond}
		c, err := d.DialContext(s.f.ctx, "tcp4", addr)
		if err == nil {
			_ = c.Close()
			p.bot, err = awgowner.New(awgowner.Config{
				Address: addr, CertFile: filepath.Join(pair, "bot.crt"), KeyFile: filepath.Join(pair, "bot.key"),
				ServerCAFile: filepath.Join(pair, "ca.crt"), ServerSHA256: sha256.Sum256(s.pki.agent.cert.Raw),
				BindingID: s.endpoint.Target.BindingID, Generation3: s.endpoint.Generation3,
			})
			if err != nil {
				t.Fatal("configure trusted owner adapter")
			}
			defer p.bot.Close()
			run(p)
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("owner process failed to listen")
}

func (p ownerProcess) post(t *testing.T, path string, body map[string]any, status int) []byte {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal("encode owner process request")
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, p.url+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatal("create owner process request")
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := p.client.Do(req)
	if err != nil {
		t.Fatal("owner process connection failed")
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if err != nil || res.StatusCode != status || res.Header.Get("Cache-Control") != "no-store" || (status != 200 && len(b) > 0) {
		t.Fatalf("owner process status=%d expected=%d", res.StatusCode, status)
	}
	return b
}

func (s ownerSimulator) processLifecycle(t *testing.T, serverKey, protection string, check func(string, ...awgdevices.Device)) {
	t.Helper()
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal("create device key")
	}
	v := awgdevices.Device{Revision: 1, Reservation: awgdevices.Reservation{
		Identity:  awgdevices.Identity{OwnerID: s.ownerID, ProfileID: s.endpoint.ProfileID, DeviceID: uuid.New()},
		PublicKey: base64.StdEncoding.EncodeToString(key.PublicKey().Bytes()), PeerIP: netip.MustParseAddr("10.66.66.9"),
	}}
	var issue map[string]any
	s.withProcess(t, func(p ownerProcess) {
		version := map[string]any{"ownerId": s.ownerID, "telegramId": s.telegram}
		var result struct{ OwnerVersion int64 }
		if json.Unmarshal(p.post(t, "/v1/awg/owner-version", version, 200), &result) != nil || result.OwnerVersion != s.version+2 {
			t.Fatal("owner process did not resolve updated identity")
		}
		s.version = result.OwnerVersion
		other := greR2IssueCertificate(t, &s.pki.ca, x509.ExtKeyUsageClientAuth)
		for _, caller := range []*greR2Certificate{nil, &other} {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, p.url+"/v1/awg/owner-version", nil)
			if err != nil {
				t.Fatal("create TLS probe")
			}
			res, err := p.connect(t, caller).Do(req)
			if err == nil {
				res.Body.Close()
				t.Fatal("unpinned caller reached HTTP handler")
			}
		}
		p.post(t, "/api/auth/status", version, 400)
		p.post(t, "/sub/test", version, 400)
		body := s.request(v)
		body["ownerVersion"] = s.version - 2
		p.post(t, "/v1/awg/reserve", body, 409)
		body = s.request(v)
		body["generation"] = 1
		if s.endpoint.Generation3 {
			body["generation"] = 3
		}
		p.post(t, "/v1/awg/reserve", body, 400)
		body["bindingId"] = uuid.New()
		p.post(t, "/v1/awg/reserve", body, 409)
		body["bindingId"] = s.endpoint.Target.BindingID
		if s.endpoint.Generation3 {
			body["generation"] = 1
		} else {
			body["generation"] = 3
		}
		p.post(t, "/v1/awg/reserve", body, 409)
		issue, _ = s.issueThroughProcess(t, p, v, key, serverKey, protection)
		check("service-active", v)
	})
	s.withProcess(t, func(p ownerProcess) {
		p.post(t, "/v1/awg/issue", issue, 409)
		other, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal("generate second device key")
		}
		b := awgdevices.Device{Revision: 1, Reservation: awgdevices.Reservation{
			Identity:  awgdevices.Identity{OwnerID: s.ownerID, ProfileID: s.endpoint.ProfileID, DeviceID: uuid.New()},
			PublicKey: base64.StdEncoding.EncodeToString(other.PublicKey().Bytes()), PeerIP: netip.MustParseAddr("10.66.66.10"),
		}}
		_, revision := s.issueThroughProcess(t, p, b, other, serverKey, protection)
		s.checkSchedulerHealth(t, false)
		check("service-pair", v, b)
		s.checkSchedulerHealth(t, true)
		s.verifyScheduledRemoval(t, p, v, b, revision, check)
		writeE4BridgeMarker(t, filepath.Join(os.Getenv("ICESLAB_E4_AWG_BRIDGE_DIR"), "sdk.checked"))
	})
}
