package awgowner

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type ownerTestCA struct {
	cert *x509.Certificate
	key  ed25519.PrivateKey
	file string
}

func newOwnerTestCA(t *testing.T, name string) ownerTestCA {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Minute),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err = x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return ownerTestCA{cert, key, writeOwnerTestPEM(t, name+".crt", "CERTIFICATE", der)}
}

func (ca ownerTestCA) leaf(t *testing.T, usage x509.ExtKeyUsage, ip string) (cert, key string, der []byte) {
	t.Helper()
	pub, signer, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(int64(usage) + 2), NotBefore: ca.cert.NotBefore, NotAfter: ca.cert.NotAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage},
	}
	if ip != "" {
		template.IPAddresses = []net.IP{net.ParseIP(ip)}
	}
	der, err = x509.CreateCertificate(rand.Reader, template, ca.cert, pub, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	privateDER, err := x509.MarshalPKCS8PrivateKey(signer)
	if err != nil {
		t.Fatal(err)
	}
	return writeOwnerTestPEM(t, "leaf.crt", "CERTIFICATE", der),
		writeOwnerTestPEM(t, "leaf.key", "PRIVATE KEY", privateDER), der
}

func writeOwnerTestPEM(t *testing.T, name, kind string, der []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func newOwnerTestServer(t *testing.T, serverCA, clientCA ownerTestCA, serverIP string, handler http.Handler) (*httptest.Server, [32]byte) {
	t.Helper()
	certFile, keyFile, der := serverCA.leaf(t, x509.ExtKeyUsageServerAuth, serverIP)
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(clientCA.cert)
	srv := httptest.NewUnstartedServer(handler)
	srv.EnableHTTP2 = true
	srv.TLS = &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pair},
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots,
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, sha256.Sum256(der)
}

func TestOwnerTransportTLSAndPin(t *testing.T) {
	ca, foreign := newOwnerTestCA(t, "local"), newOwnerTestCA(t, "foreign")
	cert, key, _ := ca.leaf(t, x509.ExtKeyUsageClientAuth, "")
	foreignCert, foreignKey, _ := foreign.leaf(t, x509.ExtKeyUsageClientAuth, "")
	var calls atomic.Int32
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Proto != "HTTP/1.1" || r.TLS == nil || len(r.TLS.VerifiedChains) != 1 {
			t.Error("request must use HTTP/1.1 with a verified client certificate")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/awg/owner-version" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("unexpected request shape")
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil || string(raw) != `{"telegramId":7}` {
			t.Error("unexpected request body")
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, `{"ownerVersion":7}`)
	})
	srv, pin := newOwnerTestServer(t, ca, ca, "127.0.0.1", h)
	badSAN, badSANPin := newOwnerTestServer(t, ca, ca, "127.0.0.2", h)
	base := Config{Address: srv.Listener.Addr().String(), CertFile: cert, KeyFile: key, ServerCAFile: ca.file, ServerSHA256: pin}

	for _, tc := range []struct {
		name string
		edit func(*Config)
		want error
	}{
		{"trusted and pinned", func(*Config) {}, nil},
		{"wrong pin", func(c *Config) { c.ServerSHA256[0] ^= 1 }, ErrUnavailable},
		{"wrong CA even with right pin", func(c *Config) { c.ServerCAFile = foreign.file }, ErrUnavailable},
		{"wrong IP SAN even with right pin", func(c *Config) {
			c.Address, c.ServerSHA256 = badSAN.Listener.Addr().String(), badSANPin
		}, ErrUnavailable},
		{"untrusted client leaf", func(c *Config) { c.CertFile, c.KeyFile = foreignCert, foreignKey }, ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base
			tc.edit(&cfg)
			client, err := newTransport(cfg)
			if err != nil {
				t.Fatal(err)
			}
			transport := client.Transport.(*http.Transport)
			if transport.Proxy != nil || !transport.DisableKeepAlives || transport.Protocols.HTTP2() || client.Timeout <= 0 {
				t.Fatal("unexpected proxy, HTTP or timeout settings")
			}
			before := calls.Load()
			got, err := post(t.Context(), client, cfg.Address, "owner-version", map[string]int64{"telegramId": 7})
			if !errors.Is(err, tc.want) {
				t.Fatalf("expected %v, got %v", tc.want, err)
			}
			if tc.want == nil {
				if string(got) != `{"ownerVersion":7}` || calls.Load() != before+1 {
					t.Fatal("expected exactly one accepted request")
				}
			} else if got != nil || calls.Load() != before {
				t.Fatal("TLS failure reached the handler or returned a body")
			}
		})
	}
}

func TestOwnerTransportRefusesUnsafeConfiguration(t *testing.T) {
	for _, address := range []string{
		"localhost:3210", "0.0.0.0:3210", "192.0.2.9:3210", "[::]:3210",
		"127.0.0.1:0", "127.0.0.1:03210", "127.0.0.1:65536", " 127.0.0.1:3210",
		"[::ffff:127.0.0.1]:3210", "[::1%lo]:3210", "[0:0:0:0:0:0:0:1]:3210",
	} {
		if validOwnerAddress(address) {
			t.Fatalf("accepted unsafe address %q", address)
		}
	}
	for _, address := range []string{"127.0.0.2:3210", "[::1]:3210"} {
		if !validOwnerAddress(address) {
			t.Fatalf("refused canonical loopback %q", address)
		}
	}
	if _, err := newTransport(Config{Address: "[::1]:3210"}); !errors.Is(err, ErrInvalid) {
		t.Fatal("an empty pin was accepted")
	}
	if _, err := newTransport(Config{Address: "127.0.0.1:3210", ServerSHA256: [32]byte{1}, CertFile: filepath.Join(t.TempDir(), "private-missing.crt")}); err != ErrInvalid {
		t.Fatal("certificate loading error was accepted or disclosed")
	}
}

func TestOwnerPostResponseContract(t *testing.T) {
	ca := newOwnerTestCA(t, "response")
	cert, key, _ := ca.leaf(t, x509.ExtKeyUsageClientAuth, "")
	var calls atomic.Int32
	type reply struct {
		status                             int
		cache, contentType, body, redirect string
	}
	for _, tc := range []struct {
		name, action string
		reply        reply
		want         error
	}{
		{"reserve JSON", "reserve", reply{200, "private, No-Store", "application/json", `{"revision":1}`, ""}, nil},
		{"issue 64 KiB", "issue", reply{200, "no-store", "application/json", `{"x":"` + strings.Repeat("a", ownerResponseLimit-8) + `"}`, ""}, nil},
		{"revoke empty", "revoke", reply{202, "no-store", "", "", ""}, nil},
		{"revoke nonempty", "revoke", reply{202, "no-store", "", " ", ""}, ErrResponse},
		{"revoke wrong status", "revoke", reply{200, "no-store", "", "", ""}, ErrResponse},
		{"malformed JSON", "issue", reply{200, "no-store", "application/json", "{", ""}, ErrResponse},
		{"untyped JSON", "issue", reply{200, "no-store", "", "{}", ""}, ErrResponse},
		{"missing no-store", "issue", reply{200, "private", "application/json", "{}", ""}, ErrResponse},
		{"no-store inside extension", "issue", reply{200, `ext="private,no-store,suffix"`, "application/json", "{}", ""}, ErrResponse},
		{"over 64 KiB", "issue", reply{200, "no-store", "application/json", strings.Repeat(" ", ownerResponseLimit-1) + "{}", ""}, ErrResponse},
		{"redirect to GET refused", "issue", reply{303, "no-store", "", "", "/v1/awg/revoke"}, ErrResponse},
		{"redirect with POST refused", "issue", reply{307, "no-store", "", "", "/v1/awg/revoke"}, ErrResponse},
		{"bad request", "issue", reply{400, "", "", "private details", ""}, ErrRejected},
		{"forbidden", "issue", reply{403, "", "", "private details", ""}, ErrRejected},
		{"conflict", "issue", reply{409, "", "", "private details", ""}, ErrConflict},
		{"unavailable", "issue", reply{503, "", "", "private details", ""}, ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, pin := newOwnerTestServer(t, ca, ca, "127.0.0.1", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Path != "/v1/awg/"+tc.action {
					t.Error("request was redirected")
				}
				if tc.reply.cache != "" {
					w.Header().Set("Cache-Control", tc.reply.cache)
				}
				if tc.reply.contentType != "" {
					w.Header().Set("Content-Type", tc.reply.contentType)
				}
				if tc.reply.redirect != "" {
					w.Header().Set("Location", tc.reply.redirect)
				}
				w.WriteHeader(tc.reply.status)
				_, _ = io.WriteString(w, tc.reply.body)
			}))
			cfg := Config{Address: srv.Listener.Addr().String(), CertFile: cert, KeyFile: key, ServerCAFile: ca.file, ServerSHA256: pin}
			client, err := newTransport(cfg)
			if err != nil {
				t.Fatal(err)
			}
			before := calls.Load()
			got, err := post(t.Context(), client, cfg.Address, tc.action, struct{}{})
			if err != tc.want || calls.Load() != before+1 {
				t.Fatalf("unexpected status classification or retry: %v", err)
			}
			if (err == nil && string(got) != tc.reply.body) || (err != nil && got != nil) {
				t.Fatal("unexpected response body")
			}
			if _, err := post(t.Context(), client, cfg.Address, "issue/../revoke", struct{}{}); err != ErrInvalid || calls.Load() != before+1 {
				t.Fatal("invalid action reached the network")
			}
		})
	}
}
