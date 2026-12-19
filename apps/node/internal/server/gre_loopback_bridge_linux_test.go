//go:build linux

package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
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
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/chain"
	"github.com/icecompany-tech/iceslab/apps/node/internal/payload"
	wire "github.com/icecompany-tech/iceslab/apps/node/internal/grewire"
)

type greLoopbackCert struct {
	cert    *x509.Certificate
	key     ed25519.PrivateKey
	certPEM string
	keyPEM  string
}

func greLoopbackMakeCert(t *testing.T, ca *greLoopbackCert, usage x509.ExtKeyUsage) greLoopbackCert {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: serial, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature}
	issuer, signer := tmpl, key
	if ca == nil {
		tmpl.IsCA = true
		tmpl.KeyUsage |= x509.KeyUsageCertSign
	} else {
		issuer, signer = ca.cert, ca.key
		tmpl.ExtKeyUsage = []x509.ExtKeyUsage{usage}
		if usage == x509.ExtKeyUsageServerAuth {
			tmpl.DNSNames = []string{"localhost"}
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, issuer, pub, signer)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return greLoopbackCert{cert: cert, key: key,
		certPEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		keyPEM:  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))}
}

func TestGRELoopbackBridgeNodeRemoveOnly(t *testing.T) {
	ca := greLoopbackMakeCert(t, nil, 0)
	nodeCert := greLoopbackMakeCert(t, &ca, x509.ExtKeyUsageServerAuth)
	panelCert := greLoopbackMakeCert(t, &ca, x509.ExtKeyUsageClientAuth)
	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)
	nodePair, err := tls.X509KeyPair([]byte(nodeCert.certPEM), []byte(nodeCert.keyPEM))
	if err != nil {
		t.Fatal(err)
	}
	nodeID, peerID, linkID, attemptID, peerGeneration := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	panelPin := sha256.Sum256(panelCert.cert.Raw)

	srv, err := New(Config{Logger: slog.Default(), Payload: &payload.Payload{NodeID: nodeID.String(), PanelClientFingerprint: hex.EncodeToString(panelPin[:])}})
	if err != nil {
		t.Fatal(err)
	}
	var fake *greControlFake
	resolver := func(_ context.Context, intent wire.GREAdmittedIntent, slot int, spec chain.GRESpec) (greAdmission, error) {
		if slot != 3 || spec.LinkID != linkID || intent.PeerGeneration != peerGeneration {
			return greAdmission{}, errors.New("synthetic admission mismatch")
		}
		if fake == nil {
			fake = &greControlFake{generation: intent.Generation}
		}
		if intent.RemoveOnly {
			return greAdmission{coordinator: fake, withdraws: 7}, nil
		}
		return greAdmission{coordinator: fake, confirm: func(_ context.Context, _ chain.GREAttempt, phase chain.GREPhase) (chain.GREProof, error) {
			return chain.GREProof{Phase: phase}, nil
		}}, nil
	}
	if err := srv.installGREEndpoints(resolver); err != nil {
		t.Fatal(err)
	}

	https := httptest.NewUnstartedServer(srv.routes())
	https.Config.ErrorLog = log.New(io.Discard, "", 0)
	https.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{nodePair}, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert}
	https.StartTLS()
	t.Cleanup(https.Close)
	clientPair, err := tls.X509KeyPair([]byte(panelCert.certPEM), []byte(panelCert.keyPEM))
	if err != nil {
		t.Fatal(err)
	}
	httpClient := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, Certificates: []tls.Certificate{clientPair}, ServerName: "localhost"}}}
	t.Cleanup(httpClient.CloseIdleConnections)
	call := func(method, path string, body any, want int) []byte {
		t.Helper()
		var raw []byte
		if body != nil {
			raw, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		req, err := http.NewRequestWithContext(t.Context(), method, https.URL+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := httpClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, readErr := io.ReadAll(res.Body)
		if res.StatusCode != want || readErr != nil {
			t.Fatalf("%s %s status=%d want=%d", method, path, res.StatusCode, want)
		}
		return data
	}
	var boot wire.GREGeneration
	if err := json.Unmarshal(call(http.MethodGet, wire.GREGenerationPath, nil, http.StatusOK), &boot); err != nil || boot.NodeID != nodeID || boot.Generation == uuid.Nil {
		t.Fatalf("invalid generation: %v", err)
	}
	material := wire.ChainGRETunnel{LinkID: linkID.String(), Revision: "7", Iface: "gre-l3", LocalOuter: "198.51.100.2", RemoteOuter: "198.51.100.3", LocalInnerCIDR: "172.23.197.1/32", RemoteInner: "172.23.197.2", MTU: 1400}
	intent := wire.GREAdmittedIntent{GREIdentity: wire.GREIdentity{LinkID: linkID, Revision: "7", AttemptID: attemptID, NodeID: nodeID, PeerNodeID: peerID, Generation: boot.Generation, PeerGeneration: peerGeneration}, Material: material, ValidUntil: time.Now().UTC().Add(20 * time.Second)}
	wrongGeneration := intent
	wrongGeneration.Generation = uuid.New()
	call(http.MethodPost, wire.GREIntentPath, wrongGeneration, http.StatusConflict)
	wrongNode := intent
	wrongNode.NodeID = uuid.New()
	call(http.MethodPost, wire.GREIntentPath, wrongNode, http.StatusForbidden)
	call(http.MethodPost, wire.GREIntentPath, intent, http.StatusNoContent)
	for _, phase := range []wire.GREPhase{wire.GREPrepare, wire.GREProbe, wire.GREActivate} {
		var ack greControlACK
		if err := json.Unmarshal(call(http.MethodPost, wire.GREControlPath, wire.GRECommand{GREIdentity: intent.GREIdentity, Command: phase}, http.StatusOK), &ack); err != nil || ack.Phase == "" {
			t.Fatalf("normal phase %s failed: %v", phase, err)
		}
	}
	if fake == nil || fake.phase != chain.GREActivated {
		t.Fatal("normal synthetic coordinator did not reach activation")
	}

	cleanup := intent
	cleanup.Revision, cleanup.Material.Revision, cleanup.AttemptID = "8", "8", uuid.New()
	cleanup.ValidUntil = time.Now().UTC().Add(10 * time.Second)
	cleanup.RemoveOnly = true
	call(http.MethodPost, wire.GREIntentPath, cleanup, http.StatusNoContent)
	wrongCommandGeneration := cleanup.GREIdentity
	wrongCommandGeneration.Generation = uuid.New()
	call(http.MethodPost, wire.GREControlPath, wire.GRECommand{GREIdentity: wrongCommandGeneration, Command: wire.GRERemove}, http.StatusConflict)
	wrongCommandPeer := cleanup.GREIdentity
	wrongCommandPeer.PeerNodeID = uuid.New()
	call(http.MethodPost, wire.GREControlPath, wire.GRECommand{GREIdentity: wrongCommandPeer, Command: wire.GRERemove}, http.StatusConflict)
	wrongCommandNode := cleanup.GREIdentity
	wrongCommandNode.NodeID = uuid.New()
	call(http.MethodPost, wire.GREControlPath, wire.GRECommand{GREIdentity: wrongCommandNode, Command: wire.GRERemove}, http.StatusForbidden)
	for _, phase := range []wire.GREPhase{wire.GREPrepare, wire.GREProbe, wire.GREActivate} {
		call(http.MethodPost, wire.GREControlPath, wire.GRECommand{GREIdentity: cleanup.GREIdentity, Command: phase}, http.StatusConflict)
	}
	var removed greControlACK
	if err := json.Unmarshal(call(http.MethodPost, wire.GREControlPath, wire.GRECommand{GREIdentity: cleanup.GREIdentity, Command: wire.GRERemove}, http.StatusOK), &removed); err != nil || removed.Phase != wire.GRERemoved || removed.ExpiresAt != nil {
		t.Fatalf("invalid remove-only ACK: %v", err)
	}
	if !fake.removed {
		t.Fatal("remove-only did not withdraw the previous coordinator")
	}

	extended := cleanup
	extended.ValidUntil = cleanup.ValidUntil.Add(10 * time.Second)
	call(http.MethodPost, wire.GREIntentPath, extended, http.StatusNoContent)
	tooLong := extended
	tooLong.ValidUntil = time.Now().UTC().Add(31 * time.Second)
	call(http.MethodPost, wire.GREIntentPath, tooLong, http.StatusConflict)
	for name, changed := range map[string]wire.GREAdmittedIntent{
		"lower revision":   func() wire.GREAdmittedIntent { x := extended; x.Revision, x.Material.Revision = "7", "7"; return x }(),
		"changed material": func() wire.GREAdmittedIntent { x := extended; x.Material.Iface = "gre-l4"; return x }(),
		"changed attempt":  func() wire.GREAdmittedIntent { x := extended; x.AttemptID = uuid.New(); return x }(),
	} {
		t.Run(name, func(t *testing.T) {
			call(http.MethodPost, wire.GREIntentPath, changed, http.StatusConflict)
		})
	}
}
