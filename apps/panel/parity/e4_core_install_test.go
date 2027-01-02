package parity_test

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

type coreInstallCapture struct {
	mu         sync.Mutex
	puts       atomic.Int32
	health     atomic.Int32
	request    map[string]any
	requestID  uuid.UUID
	clientCert []byte
}

type coreInstallCertificate struct {
	cert    *x509.Certificate
	certPEM string
	keyPEM  string
}

type coreInstallPKI struct {
	ca, panel, agent coreInstallCertificate
}

func TestE4CoreInstallOperatorPostgres(t *testing.T) {
	withProductAccessOperator(t, func(f productAccessOperator) {
		if !f.login(t) {
			t.Fatal("admin login failed")
		}
		pki := coreInstallRSApki(t)
		if _, err := f.pool.Exec(f.ctx, `INSERT INTO keygen_ca(id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem)
			VALUES(1,$1,$2,$3,$4)`, pki.ca.certPEM, pki.ca.keyPEM, pki.panel.certPEM, pki.panel.keyPEM); err != nil {
			t.Fatal("seed core-install mTLS authority")
		}

		nodeID := uuid.MustParse("00000000-0000-4000-8000-000000000401")
		requestID := uuid.MustParse("00000000-0000-4000-8000-000000000411")
		agent, capture := coreInstallAgent(t, pki, requestID, nodeID)
		f.cleanup(func() {
			agent.Close()
			_, _ = f.pool.Exec(f.ctx, "DELETE FROM nodes WHERE id=$1", nodeID)
			_, _ = f.pool.Exec(f.ctx, "DELETE FROM keygen_ca WHERE id=1")
		})
		if _, err := f.pool.Exec(f.ctx, `INSERT INTO nodes(id,name,address,status,heartbeat_secret,last_inbound_sync_at,updated_at)
			VALUES($1,'core-install-operator',$2,'online',decode(repeat('02',32),'hex'),now(),now())`, nodeID, agent.Listener.Addr().String()); err != nil {
			t.Fatal("seed core-install node")
		}

		payload := map[string]any{"engine": "xray", "release": "xray@26.3.27", "requestId": requestID.String(), "confirmed": true}
		path := "/api/nodes/" + nodeID.String() + "/core-installations"
		limited := "icp_core_install_limited"
		digest := sha256.Sum256([]byte(limited))
		f.exec(`INSERT INTO api_tokens(id,name,token_hash,scopes,operations,created_by_admin_id)
			VALUES($1,'core-install-limited',$2,'["regions:read"]','["GET /api/regions"]',$3)`, uuid.New(), hex.EncodeToString(digest[:]), f.admin)
		status, body := f.request(t, false, http.MethodPost, path, payload, f.origin, limited)
		if status != http.StatusForbidden {
			t.Fatalf("insufficient core-install rights: HTTP %d (%s)", status, responseError(body))
		}
		status, body = f.request(t, false, http.MethodPost, path, payload, f.origin)
		if status != http.StatusUnauthorized {
			t.Fatalf("anonymous core-install request: HTTP %d (%s)", status, responseError(body))
		}

		status, body = f.request(t, true, http.MethodPost, path, payload, f.origin)
		if status != http.StatusAccepted {
			t.Fatalf("core-install POST: HTTP %d (%s)", status, responseError(body))
		}
		op, ok := body["operation"].(map[string]any)
		if !ok {
			t.Fatal("core-install POST omitted operation")
		}
		if mapString(op, "id") != requestID.String() {
			t.Fatal("core-install POST returned the wrong operation id")
		}
		if mapString(op, "engine") != "xray" || mapString(op, "status") != "succeeded" {
			t.Fatal("core-install POST returned the wrong operation state")
		}
		if !mapBool(op, "confirmedByAgent") || mapString(op, "version") != "26.3.27" || !mapBool(op, "agentReachable") {
			t.Fatal("core-install POST did not return the signed ACK operation")
		}
		if capture.health.Load() != 1 {
			t.Fatal("core-install did not perform exactly one health poll")
		}
		if capture.puts.Load() != 1 {
			t.Fatal("core-install dispatched more than one PUT")
		}
		if !capture.validRequest(t, nodeID) {
			t.Fatal("core-install dispatch was not a valid signed PUT")
		}
		assertNoCoreInstallSecrets(t, body)

		getPath := path + "/" + requestID.String()
		status, body = f.request(t, true, http.MethodGet, getPath, nil, f.origin)
		if status != http.StatusOK || mapString(body, "id") != requestID.String() || mapString(body, "status") != "succeeded" || mapString(body, "version") != "26.3.27" || !mapBool(body, "confirmedByAgent") {
			t.Fatal("core-install GET did not confirm the durable public operation")
		}
		assertNoCoreInstallSecrets(t, body)

		healthBeforeReplay := capture.health.Load()
		status, body = f.request(t, true, http.MethodPost, path, payload, f.origin)
		if status != http.StatusAccepted || mapString(mapObject(body, "operation"), "status") != "succeeded" || mapString(mapObject(body, "operation"), "version") != "26.3.27" || !mapBool(mapObject(body, "operation"), "confirmedByAgent") || capture.puts.Load() != 1 || capture.health.Load() != healthBeforeReplay {
			t.Fatal("same live core-install request was not replayed without dispatch")
		}
		assertNoCoreInstallSecrets(t, body)

		agent.Close()
		f.exec("UPDATE nodes SET address='127.0.0.1:1' WHERE id=$1", nodeID)
		status, body = f.request(t, true, http.MethodPost, path, payload, f.origin)
		if status != http.StatusAccepted || mapString(mapObject(body, "operation"), "status") != "succeeded" || mapString(mapObject(body, "operation"), "version") != "26.3.27" || !mapBool(mapObject(body, "operation"), "confirmedByAgent") || capture.puts.Load() != 1 || capture.health.Load() != healthBeforeReplay {
			t.Fatal("same core-install request was not replayed without node I/O")
		}
		assertNoCoreInstallSecrets(t, body)

		changed := map[string]any{"engine": "xray", "release": "xray@26.3.26", "requestId": requestID.String(), "confirmed": true}
		status, body = f.request(t, true, http.MethodPost, path, changed, f.origin)
		if status != http.StatusConflict || responseError(body) != "INSTALL_ID_CONFLICT" {
			t.Fatal("changed core-install intent was not rejected")
		}

	})
}

func coreInstallRSApki(t *testing.T) coreInstallPKI {
	t.Helper()
	newKey := func(label string) *rsa.PrivateKey {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatalf("generate synthetic RSA %s key", label)
		}
		return key
	}
	caKey := newKey("CA")
	now := time.Now().Add(-time.Minute)
	caTemplate := &x509.Certificate{SerialNumber: big.NewInt(400), NotBefore: now, NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal("create synthetic RSA CA")
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil || !caCert.IsCA {
		t.Fatal("synthetic RSA CA is unusable")
	}
	encode := func(certDER []byte, key *rsa.PrivateKey) coreInstallCertificate {
		keyDER, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal("encode synthetic RSA key")
		}
		cert, err := x509.ParseCertificate(certDER)
		if err != nil {
			t.Fatal("parse synthetic RSA certificate")
		}
		return coreInstallCertificate{cert: cert, certPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})), keyPEM: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))}
	}
	issue := func(serial int64, usage x509.ExtKeyUsage, loopback bool, label string) coreInstallCertificate {
		key := newKey(label)
		template := &x509.Certificate{SerialNumber: big.NewInt(serial), NotBefore: now, NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage}, BasicConstraintsValid: true}
		if loopback {
			template.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
		}
		der, err := x509.CreateCertificate(rand.Reader, template, caCert, &key.PublicKey, caKey)
		if err != nil {
			t.Fatalf("issue synthetic RSA %s certificate", label)
		}
		return encode(der, key)
	}
	panel := issue(401, x509.ExtKeyUsageClientAuth, false, "panel client")
	agent := issue(402, x509.ExtKeyUsageServerAuth, true, "agent server")
	if _, ok := caCert.PublicKey.(*rsa.PublicKey); !ok || len(agent.cert.IPAddresses) != 1 || !agent.cert.IPAddresses[0].Equal(net.ParseIP("127.0.0.1")) || len(agent.cert.ExtKeyUsage) != 1 || agent.cert.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth || len(panel.cert.ExtKeyUsage) != 1 || panel.cert.ExtKeyUsage[0] != x509.ExtKeyUsageClientAuth {
		t.Fatal("synthetic RSA CA/leaf usage or loopback SAN is invalid")
	}
	return coreInstallPKI{ca: encode(caDER, caKey), panel: panel, agent: agent}
}

func coreInstallAgent(t *testing.T, pki coreInstallPKI, requestID, nodeID uuid.UUID) (*httptest.Server, *coreInstallCapture) {
	t.Helper()
	capture := &coreInstallCapture{requestID: requestID}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			capture.puts.Add(1)
		}
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		capture.mu.Lock()
		if len(r.TLS.PeerCertificates) > 0 {
			capture.clientCert = append([]byte(nil), r.TLS.PeerCertificates[0].Raw...)
		}
		capture.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/healthz":
			capture.health.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "arch": "amd64", "cores": []map[string]any{{"name": "xray", "engine": "xray", "version": "26.3.27", "running": true, "installed": true}}})
		case r.Method == http.MethodPut && r.URL.Path == "/core-installations/"+requestID.String():
			var input map[string]any
			data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			if err == nil {
				err = json.Unmarshal(data, &input)
			}
			if err != nil || mapString(input, "ticket") == "" || mapString(input, "certificate") == "" || mapString(input, "signature") == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			capture.mu.Lock()
			capture.request = input
			capture.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": requestID.String(), "engine": "xray", "status": "succeeded", "version": "26.3.27"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	serverCert, err := tls.X509KeyPair([]byte(pki.agent.certPEM), []byte(pki.agent.keyPEM))
	if err != nil {
		t.Fatal("create core-install agent certificate")
	}
	roots := x509.NewCertPool()
	roots.AddCert(pki.ca.cert)
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{serverCert}, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert}
	server.StartTLS()
	return server, capture
}

func (c *coreInstallCapture) validRequest(t *testing.T, nodeID uuid.UUID) bool {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	var ticket struct {
		Purpose      string    `json:"purpose"`
		ID           uuid.UUID `json:"id"`
		NodeID       uuid.UUID `json:"nodeId"`
		Engine       string    `json:"engine"`
		Arch         string    `json:"arch"`
		CoreVersions map[string]struct {
			Version string `json:"version"`
			Tag     string `json:"tag"`
			Assets  map[string]struct {
				File string `json:"file"`
				URL  string `json:"url"`
				SHA  string `json:"sha256"`
			} `json:"assets"`
		} `json:"coreVersions"`
	}
	raw, err := base64.RawURLEncoding.DecodeString(mapString(c.request, "ticket"))
	if err != nil || json.Unmarshal(raw, &ticket) != nil {
		return false
	}
	block, _ := pem.Decode([]byte(mapString(c.request, "certificate")))
	if block == nil {
		return false
	}
	cert, certErr := x509.ParseCertificate(block.Bytes)
	signature, signatureErr := base64.RawURLEncoding.DecodeString(mapString(c.request, "signature"))
	digest := sha256.Sum256(raw)
	if certErr != nil || signatureErr != nil || !bytes.Equal(cert.Raw, c.clientCert) {
		return false
	}
	public, ok := cert.PublicKey.(*rsa.PublicKey)
	if !ok || rsa.VerifyPKCS1v15(public, crypto.SHA256, digest[:], signature) != nil {
		return false
	}
	release := ticket.CoreVersions["xray"]
	asset := release.Assets["amd64"]
	return ticket.Purpose == "iceslab.core-install.v1" && ticket.ID == c.requestID && ticket.NodeID == nodeID && ticket.Engine == "xray" && ticket.Arch == "amd64" && release.Version == "26.3.27" && release.Tag == "v26.3.27" && asset.File != "" && strings.HasPrefix(asset.URL, "https://github.com/") && len(asset.SHA) == 64 && mapString(c.request, "certificate") != "" && mapString(c.request, "signature") != ""
}

func assertNoCoreInstallSecrets(t *testing.T, body map[string]any) {
	t.Helper()
	var walk func(map[string]any)
	walk = func(object map[string]any) {
		for key, value := range object {
			switch key {
			case "ticket", "signature", "certificate", "privateKey", "private_key":
				t.Fatal("core-install response exposed private material")
			}
			if nested, ok := value.(map[string]any); ok {
				walk(nested)
			}
		}
	}
	walk(body)
}

func mapObject(body map[string]any, key string) map[string]any {
	value, _ := body[key].(map[string]any)
	return value
}
