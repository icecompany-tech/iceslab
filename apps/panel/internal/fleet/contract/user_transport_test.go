package contract

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
	"github.com/jackc/pgx/v5"
)

type userTransportDB struct {
	sqlcgen.DBTX
	id     uuid.UUID
	target sqlcgen.UserTransportTargetRow
	err    error
}

type userTargetScan struct {
	target sqlcgen.UserTransportTargetRow
	err    error
}

func (db *userTransportDB) QueryRow(ctx context.Context, _ string, args ...any) pgx.Row {
	if ctx.Err() != nil {
		return userTargetScan{err: ctx.Err()}
	}
	if len(args) != 1 || args[0] != db.id {
		return userTargetScan{err: pgx.ErrNoRows}
	}
	return userTargetScan{db.target, db.err}
}
func (r userTargetScan) Scan(dst ...any) error {
	if r.err != nil {
		return r.err
	}
	*dst[0].(*string) = r.target.Address
	*dst[1].(*string) = r.target.CertPem
	*dst[2].(**string) = r.target.PanelClientCertPem
	*dst[3].(**string) = r.target.PanelClientKeyPem
	return nil
}

// The CA, client and server pairs exist only in this test's memory.
type transportTestCert struct {
	cert            *x509.Certificate
	key             ed25519.PrivateKey
	certPEM, keyPEM string
}

func transportCert(t *testing.T, ca *transportTestCert, eku x509.ExtKeyUsage) transportTestCert {
	t.Helper()
	pub, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: n, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature}
	issuer, signer := leaf, k
	if ca == nil {
		leaf.IsCA = true
		leaf.KeyUsage |= x509.KeyUsageCertSign
	} else {
		issuer, signer = ca.cert, ca.key
		leaf.ExtKeyUsage = []x509.ExtKeyUsage{eku}
		if eku == x509.ExtKeyUsageServerAuth {
			leaf.DNSNames = []string{"localhost"}
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, issuer, pub, signer)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return transportTestCert{cert, k, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}))}
}

type transportTestPKI struct{ ca, agent, panel transportTestCert }

func newTransportTestPKI(t *testing.T) transportTestPKI {
	ca := transportCert(t, nil, 0)
	return transportTestPKI{ca, transportCert(t, &ca, x509.ExtKeyUsageServerAuth), transportCert(t, &ca, x509.ExtKeyUsageClientAuth)}
}

func (p transportTestPKI) serve(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	s := httptest.NewUnstartedServer(h)
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	roots := x509.NewCertPool()
	roots.AddCert(p.ca.cert)
	pair, err := tls.X509KeyPair([]byte(p.agent.certPEM), []byte(p.agent.keyPEM))
	if err != nil {
		t.Fatal(err)
	}
	pin := sha256.Sum256(p.panel.cert.Raw)
	s.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert,
		VerifyConnection: func(st tls.ConnectionState) error {
			if len(st.VerifiedChains) == 0 || sha256.Sum256(st.PeerCertificates[0].Raw) != pin {
				return errors.New("client pin mismatch")
			}
			return nil
		}}
	s.StartTLS()
	t.Cleanup(s.Close)
	_, port, err := net.SplitHostPort(s.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return net.JoinHostPort("localhost", port)
}

func (p *transportTestPKI) transport(t *testing.T, address string) (*UserTransport, *userTransportDB) {
	db := &userTransportDB{id: uuid.New(), target: sqlcgen.UserTransportTargetRow{Address: address, CertPem: p.ca.certPEM, PanelClientCertPem: &p.panel.certPEM, PanelClientKeyPem: &p.panel.keyPEM}}
	tr := NewUserTransport(NewNodes(db))
	t.Cleanup(tr.CloseIdleConnections)
	return tr, db
}

const (
	transportUser           = "7b2bd3fe-7fa1-4fa9-81c3-9c3803fe836f"
	transportRevision int64 = 9007199254740993
	testAck                 = `{"ok":true,"userId":"` + transportUser + `","revision":9007199254740993}`
)

func TestUserTransportMTLSMembership(t *testing.T) {
	p := newTransportTestPKI(t)
	type command struct {
		path string
		body map[string]json.RawMessage
	}
	received := make(chan command, 3)
	address := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.TLS.ServerName != "localhost" || r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("incorrect SNI, method or content type")
		}
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error("invalid command JSON")
		}
		received <- command{r.URL.Path, body}
		w.Header().Set("X-IceSlab-AWG-Check", "1")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "userId": body["userId"], "revision": body["revision"]})
	})
	tr, db := p.transport(t, address)
	ids := []string{"binding-one"}
	req := wire.AddUserRequest{UserID: strings.ToUpper(transportUser), ShortID: "short", Username: "name", Credentials: wire.ProtocolCredentials{HysteriaPassword: "synthetic"}, InboundIDs: &ids}
	if err := tr.AddUser(t.Context(), db.id, req, 7); err != nil {
		t.Fatal(err)
	}
	c := <-received
	var add wire.AddUserRequest
	if c.path != "/reconcileUser" || string(c.body["revision"]) != "7" || string(c.body["userId"]) != strconv.Quote(transportUser) || json.Unmarshal(c.body["add"], &add) != nil || add.UserID != transportUser || add.InboundIDs == nil || len(*add.InboundIDs) != 1 || (*add.InboundIDs)[0] != "binding-one" || add.Credentials.HysteriaPassword != "synthetic" {
		t.Error("wrong scoped add wire payload")
	}
	if err := tr.RemoveUser(t.Context(), db.id, req.UserID, 9); err != nil {
		t.Fatal(err)
	}
	c = <-received
	if c.path != "/reconcileUser" || len(c.body) != 2 || string(c.body["revision"]) != "9" || string(c.body["userId"]) != strconv.Quote(transportUser) {
		t.Error("wrong remove wire payload")
	}
	for _, rev := range []int64{0, -1} {
		if !errors.Is(tr.RemoveUser(t.Context(), db.id, transportUser, rev), errInvalidUserCommand) {
			t.Error("accepted a non-positive revision")
		}
	}
	if !errors.Is(tr.RemoveUser(t.Context(), db.id, "invalid-id", 1), errInvalidUserCommand) {
		t.Error("accepted a malformed user ID")
	}

	for _, scope := range []*[]string{nil, new([]string), &[]string{}, &[]string{" "}, &[]string{"id,other"}} {
		req.InboundIDs = scope
		if !errors.Is(tr.AddUser(t.Context(), db.id, req, 1), errInvalidUserCommand) {
			t.Error("invalid grant accepted")
		}
	}
	if !errors.Is(tr.RemoveUser(t.Context(), uuid.New(), req.UserID, 10), ErrAgentUnavailable) {
		t.Error("unknown target accepted")
	}
	select {
	case <-received:
		t.Error("unexpected request")
	default:
	}
}

func TestUserTransportMTLSIdentity(t *testing.T) {
	p := newTransportTestPKI(t)
	var calls atomic.Int32
	address := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("X-IceSlab-AWG-Check", "1")
		_, _ = io.WriteString(w, testAck)
	})
	tr, db := p.transport(t, address)
	expected := db.target
	otherCA := transportCert(t, nil, 0)
	otherClient := transportCert(t, &p.ca, x509.ExtKeyUsageClientAuth)
	_, port, _ := net.SplitHostPort(address)
	for _, tc := range []struct {
		name   string
		change func(*sqlcgen.UserTransportTargetRow)
		expect error
	}{
		{"wrong server SAN", func(r *sqlcgen.UserTransportTargetRow) { r.Address = net.JoinHostPort("127.0.0.1", port) }, ErrAgentUnconfirmed},
		{"wrong server CA", func(r *sqlcgen.UserTransportTargetRow) { r.CertPem = otherCA.certPEM }, ErrAgentUnconfirmed},
		{"other client from same CA", func(r *sqlcgen.UserTransportTargetRow) {
			r.PanelClientCertPem = &otherClient.certPEM
			r.PanelClientKeyPem = &otherClient.keyPEM
		}, ErrAgentUnconfirmed},
		{"client leaf missing", func(r *sqlcgen.UserTransportTargetRow) { r.PanelClientCertPem = nil }, ErrAgentUnavailable},
		{"CA cannot be client", func(r *sqlcgen.UserTransportTargetRow) {
			r.PanelClientCertPem = &p.ca.certPEM
			r.PanelClientKeyPem = &p.ca.keyPEM
		}, ErrAgentUnavailable},
		{"server leaf cannot be client", func(r *sqlcgen.UserTransportTargetRow) {
			r.PanelClientCertPem = &p.agent.certPEM
			r.PanelClientKeyPem = &p.agent.keyPEM
		}, ErrAgentUnavailable},
		{"mismatched key", func(r *sqlcgen.UserTransportTargetRow) { r.PanelClientKeyPem = &otherClient.keyPEM }, ErrAgentUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db.target = expected
			tc.change(&db.target)
			if err := tr.RemoveUser(t.Context(), db.id, transportUser, transportRevision); !errors.Is(err, tc.expect) {
				t.Errorf("got %v, want %v", err, tc.expect)
			}
		})
	}
	if calls.Load() != 0 {
		t.Fatal("node received an operation with unverified identity")
	}
	db.target = expected
	if err := tr.RemoveUser(t.Context(), db.id, transportUser, transportRevision); err != nil {
		t.Fatal(err)
	}
	// Rotation must also invalidate a previously healthy pooled connection.
	db.target.PanelClientCertPem = &otherClient.certPEM
	db.target.PanelClientKeyPem = &otherClient.keyPEM
	if err := tr.RemoveUser(t.Context(), db.id, transportUser, transportRevision); !errors.Is(err, ErrAgentUnconfirmed) {
		t.Error("reused old client after rotation")
	}
	if calls.Load() != 1 {
		t.Fatal("unexpected number of confirmed calls")
	}
}

func TestUserTransportRequiresExplicitAcknowledgement(t *testing.T) {
	p := newTransportTestPKI(t)
	var redirected atomic.Int32
	other := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
		redirected.Add(1)
		_, _ = io.WriteString(w, testAck)
	})
	type reply struct {
		status int
		body   string
	}
	var response atomic.Pointer[reply]
	var calls atomic.Int32
	address := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/reconcileUser" {
			t.Error("unexpected legacy route")
			w.WriteHeader(http.StatusNotFound)
			return
		}
		v := response.Load()
		w.Header().Set("X-IceSlab-AWG-Check", "1")
		if v.status == http.StatusTemporaryRedirect {
			w.Header().Set("Location", "https://"+other+"/removeUser")
		}
		w.WriteHeader(v.status)
		_, _ = io.WriteString(w, v.body)
	})
	tr, db := p.transport(t, address)
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"positive acknowledgement", 200, strings.Replace(testAck, "}", `,"more":1}`, 1), nil},
		{"refused", 200, strings.Replace(testAck, "true", "false", 1), ErrAgentUnconfirmed},
		{"legacy acknowledgement", 200, `{"ok":true}`, ErrAgentUnconfirmed},
		{"wrong user", 200, strings.Replace(testAck, transportUser, uuid.NewString(), 1), ErrAgentUnconfirmed},
		{"earlier revision", 200, strings.Replace(testAck, "9007199254740993", "9007199254740992", 1), ErrAgentUnconfirmed},
		{"later revision", 200, strings.Replace(testAck, "9007199254740993", "9007199254740994", 1), ErrAgentUnconfirmed},
		{"quoted revision", 200, strings.Replace(testAck, "9007199254740993", `"9007199254740993"`, 1), ErrAgentUnconfirmed},
		{"null", 200, `null`, ErrAgentUnconfirmed},
		{"capitalized", 200, strings.Replace(testAck, "ok", "OK", 1), ErrAgentUnconfirmed},
		{"string", 200, strings.Replace(testAck, "true", `"true"`, 1), ErrAgentUnconfirmed},
		{"ambiguous", 200, strings.Replace(testAck, "true", `false,"ok":true`, 1), ErrAgentUnconfirmed},
		{"duplicate revision", 200, strings.Replace(testAck, "}", `,"revision":9007199254740993}`, 1), ErrAgentUnconfirmed},
		{"duplicate user", 200, strings.Replace(testAck, "}", `,"userId":"`+transportUser+`"}`, 1), ErrAgentUnconfirmed},
		{"trailing", 200, testAck + `{}`, ErrAgentUnconfirmed},
		{"oversized", 200, testAck + strings.Repeat(" ", maxUserAckBytes), ErrAgentUnconfirmed},
		{"queued", 202, testAck, ErrAgentUnconfirmed},
		{"no content", 204, "", ErrAgentUnconfirmed},
		{"redirect", 307, "", ErrAgentUnconfirmed},
		{"old agent", 404, "", ErrAgentUnsupported},
		{"no method", 405, "", ErrAgentUnsupported},
		{"conflict", 409, testAck, ErrAgentUnconfirmed},
		{"shared key is accounting only", 501, `{"error":"ACCOUNTING_ONLY"}`, ErrAgentUnsupported},
		{"dormant or failed adapter", 503, `{"error":"ADAPTER_FAILED","message":"do-not-echo"}`, ErrAgentUnconfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response.Store(&reply{tc.status, tc.body})
			before := calls.Load()
			err := tr.RemoveUser(t.Context(), db.id, transportUser, transportRevision)
			if calls.Load() != before+1 {
				t.Error("wanted exactly one command, without fallback")
			}
			if !errors.Is(err, tc.want) {
				t.Errorf("got %v, want %v", err, tc.want)
			}
			if err != nil && strings.Contains(err.Error(), "do-not-echo") {
				t.Error("remote content leaked into error")
			}
		})
	}
	if redirected.Load() != 0 {
		t.Fatal("redirect received a node command")
	}
}

func TestUserTransportTimeoutAndAddress(t *testing.T) {
	for in, want := range map[string]string{"node.example": "node.example:1337", "127.0.0.1:443": "127.0.0.1:443", "node:00001": "node:1"} {
		got, err := agentAddress(in)
		if err != nil || got != want {
			t.Errorf("wrong address for %q", in)
		}
	}
	for _, in := range []string{"node:0", "node:65536", "node:", "[::1]:443", "node:80/path", "https://node", "user@node", "node?x", "node#other", "node\r\n.other"} {
		if _, err := agentAddress(in); err == nil {
			t.Error("invalid target accepted")
		}
	}
	p := newTransportTestPKI(t)
	started := make(chan struct{})
	address := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, testAck)
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	})
	tr, db := p.transport(t, address)
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	if err := tr.RemoveUser(ctx, db.id, transportUser, transportRevision); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("unconfirmed response deadline: %v", err)
	}
	select {
	case <-started:
	default:
		t.Error("response did not start")
	}
}
