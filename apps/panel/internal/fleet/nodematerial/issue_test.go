package nodematerial

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func demoInput() Input {
	return Input{NodeID: uuid.New(), Name: "node-material-test", Address: "127.0.0.1:1337", PanelURL: "https://panel.test", HeartbeatSecret: bytes.Repeat([]byte{0x53}, 32),
		CoreVersions: map[string]json.RawMessage{"xray": json.RawMessage(`{"version":"26.3.27","tag":"v26.3.27"}`)},
		CoreRecipes:  map[string]map[string]string{"tproxy-server": {"engine": "tproxy-server", "commit": strings.Repeat("a", 40)}}}
}

func decoded(t *testing.T, res Result) envelope {
	t.Helper()
	b, e := base64.RawURLEncoding.DecodeString(res.Payload)
	if e != nil {
		t.Fatal("material did not use raw URL-safe base64")
	}
	var out envelope
	if e = json.Unmarshal(b, &out); e != nil {
		t.Fatal("material is not JSON")
	}
	return out
}

func TestCertificateAndEnvelope(t *testing.T) {
	now := time.Now()
	root, err := generateAuthority(now)
	if err != nil {
		t.Fatal(err)
	}
	client, err := generateClient(root, now)
	if err != nil {
		t.Fatal(err)
	}
	if root.cert.Subject.CommonName != "Iceslab CA" || !root.cert.MaxPathLenZero || !clientUsable(root, client, now) {
		t.Fatal("incorrect issuing identities")
	}
	for _, address := range []string{"127.0.0.1:1337", "node.example.test:2000"} {
		in := demoInput()
		in.Address = address
		host, _, _ := net.SplitHostPort(address)
		payload, err := build(in, root, client, now)
		if err != nil {
			t.Fatal(err)
		}
		out := decoded(t, Result{Payload: payload})
		if out.CACertPEM != root.pem || out.NodeID != in.NodeID.String() || out.PanelURL != in.PanelURL || out.CoreRecipes["tproxy-server"]["commit"] != strings.Repeat("a", 40) || !bytes.Equal(out.CoreVersions["xray"], in.CoreVersions["xray"]) {
			t.Fatal("material metadata mismatch")
		}
		d := sha256.Sum256(client.cert.Raw)
		if out.PanelClientFingerprint != hex.EncodeToString(d[:]) {
			t.Fatal("incorrect client pin")
		}
		m := hmac.New(sha256.New, in.HeartbeatSecret)
		_, _ = m.Write([]byte(out.NodeID))
		if out.HeartbeatToken != out.NodeID+"."+base64.RawURLEncoding.EncodeToString(m.Sum(nil)) {
			t.Fatal("incorrect heartbeat signature")
		}
		material, err := loadIdentity(out.NodeCertPEM, out.NodeKeyPEM)
		if err != nil {
			t.Fatal(err)
		}
		roots := x509.NewCertPool()
		roots.AddCert(root.cert)
		for _, eku := range []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth} {
			if _, err = material.cert.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: now, DNSName: host, KeyUsages: []x509.ExtKeyUsage{eku}}); err != nil {
				t.Fatal("leaf verification failed")
			}
		}
		if material.cert.IsCA || material.cert.KeyUsage&x509.KeyUsageCertSign != 0 || material.cert.Subject.CommonName != in.Name || material.cert.NotAfter.Sub(material.cert.NotBefore) != 365*24*time.Hour {
			t.Fatal("incorrect node certificate constraints")
		}
		if material.cert.VerifyHostname("other.node.test") == nil || out.NodeKeyPEM == root.keyPEM || out.NodeKeyPEM == client.keyPEM {
			t.Fatal("incorrect node identity boundary")
		}
	}
}

func TestCertificateFromPayloadIsEphemeralPair(t *testing.T) {
	now := time.Now()
	root, err := generateAuthority(now)
	if err != nil {
		t.Fatal(err)
	}
	client, err := generateClient(root, now)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := build(demoInput(), root, client, now)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := CertificateFromPayload(payload)
	if err != nil || pair.CertPEM == "" || pair.KeyPEM == "" {
		t.Fatalf("pair: %#v, %v", pair, err)
	}
	if strings.Contains(pair.CertPEM, "PRIVATE KEY") {
		t.Fatal("certificate field contains private key")
	}
	if _, err := tls.X509KeyPair([]byte(pair.CertPEM), []byte(pair.KeyPEM)); err != nil {
		t.Fatalf("invalid ephemeral key pair: %v", err)
	}
}

func TestPanelAuthorityLifecycle(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a migrated PANEL_TEST_DATABASE_URL")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("could not connect to the test database")
	}
	defer conn.Close(ctx)
	// This test never uses the singleton in public. Every connection has the same fresh search path.
	schema := pgx.Identifier{"mat_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
	execSQL := func(db *pgx.Conn, sql string) {
		t.Helper()
		if _, e := db.Exec(ctx, sql); e != nil {
			t.Fatal(e)
		}
	}
	execSQL(conn, "CREATE SCHEMA "+schema)
	defer func() {
		_, e := conn.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		if e != nil {
			t.Error(e)
		}
	}()
	execSQL(conn, "SET search_path TO "+schema)
	execSQL(conn, "CREATE TABLE keygen_ca (LIKE public.keygen_ca INCLUDING ALL)")
	second, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("second test database connection failed")
	}
	defer second.Close(ctx)
	execSQL(second, "SET search_path TO "+schema)
	in := demoInput()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	provisional, err := Issue(ctx, tx, in)
	if err != nil || !provisional.CABootstrapped {
		t.Fatal("initial issue failed")
	}
	if e := tx.Rollback(ctx); e != nil {
		t.Fatal(e)
	}
	var count int
	if e := conn.QueryRow(ctx, "SELECT count(*) FROM keygen_ca").Scan(&count); e != nil || count != 0 {
		t.Fatal("CA survived rollback")
	}
	race := func() (Result, Result) {
		t.Helper()
		wg := sync.WaitGroup{}
		start := make(chan struct{})
		var results [2]Result
		var errs [2]error
		for i, c := range []*pgx.Conn{conn, second} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				txn, e := c.Begin(ctx)
				if e != nil {
					errs[i] = e
					return
				}
				defer txn.Rollback(ctx)
				results[i], errs[i] = Issue(ctx, txn, in)
				if errs[i] == nil {
					errs[i] = txn.Commit(ctx)
				}
			}()
		}
		close(start)
		wg.Wait()
		if errs[0] != nil || errs[1] != nil {
			t.Fatal("simultaneous issue failed", errs)
		}
		return results[0], results[1]
	}
	a, b := race()
	if a.CABootstrapped == b.CABootstrapped {
		t.Fatal("first initialization not reported once")
	}
	ea, eb := decoded(t, a), decoded(t, b)
	if ea.CACertPEM != eb.CACertPEM || ea.PanelClientFingerprint != eb.PanelClientFingerprint || ea.NodeCertPEM == eb.NodeCertPEM {
		t.Fatal("competing issuers did not agree on authorities and issue fresh leaves")
	}
	execSQL(conn, "UPDATE keygen_ca SET panel_client_cert_pem=NULL,panel_client_key_pem=NULL")
	a, b = race()
	e1, e2 := decoded(t, a), decoded(t, b)
	if a.CABootstrapped || b.CABootstrapped || e1.CACertPEM != ea.CACertPEM || e1.PanelClientFingerprint == ea.PanelClientFingerprint || e1.PanelClientFingerprint != e2.PanelClientFingerprint {
		t.Fatal("legacy backfill changed root or gave two pins")
	}
	if exe := os.Getenv("PANEL_NODE_MATERIAL_TEST_AGENT"); exe != "" {
		var panelCert, panelKey string
		if e := conn.QueryRow(ctx, "SELECT panel_client_cert_pem,panel_client_key_pem FROM keygen_ca").Scan(&panelCert, &panelKey); e != nil {
			t.Fatal("cannot read test client")
		}
		verifyAgent(t, exe, a, e1.CACertPEM, panelCert, panelKey)
	}
	execSQL(conn, "UPDATE keygen_ca SET panel_client_key_pem=NULL")
	tx, err = conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	refusal, e := Issue(ctx, tx, in)
	if e == nil || refusal != (Result{}) {
		t.Fatal("partial panel identity silently replaced")
	}
	var unchanged bool
	raw, _ := pem.Decode([]byte(e1.CACertPEM))
	if raw == nil {
		t.Fatal("invalid CA")
	}
	if e := tx.QueryRow(ctx, "SELECT cert_pem=$1 AND panel_client_key_pem IS NULL FROM keygen_ca", e1.CACertPEM).Scan(&unchanged); e != nil || !unchanged {
		t.Fatal("partial identity changed on refusal")
	}
}

func verifyAgent(t *testing.T, exe string, result Result, root, client, key string) {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	blob, err := json.Marshal([]map[string]any{{"name": "material-fixture", "port": port, "payload": result.Payload}})
	if err != nil {
		t.Fatal("encode installation fixture")
	}
	path := filepath.Join(t.TempDir(), "fleet.json")
	if err = os.WriteFile(path, blob, 0600); err != nil {
		t.Fatal("write fixture")
	}
	cmd := exec.CommandContext(t.Context(), exe, "-nodes", path, "-host", "127.0.0.1")
	if err = cmd.Start(); err != nil {
		t.Fatal("start test agent")
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM([]byte(root))
	pair, err := tls.X509KeyPair([]byte(client), []byte(key))
	if err != nil {
		t.Fatal("test client key")
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, Certificates: []tls.Certificate{pair}}}
	defer tr.CloseIdleConnections()
	h := http.Client{Transport: tr, Timeout: time.Second}
	endpoint := "https://127.0.0.1:" + strconv.Itoa(port) + "/healthz"
	for deadline := time.Now().Add(12 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		r, e := h.Get(endpoint)
		if e == nil {
			r.Body.Close()
			if r.StatusCode == 200 {
				t.Log("Go-issued material decoded by synth-agent; pinned mTLS health returned 200")
				return
			}
			t.Fatal(fmt.Errorf("unexpected agent HTTP status %d", r.StatusCode))
		}
	}
	t.Fatal("agent did not accept the intended client and CA")
}
