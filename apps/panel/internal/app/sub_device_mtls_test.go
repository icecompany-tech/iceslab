package app

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"

	"crypto/x509"
	"encoding/pem"
	"errors"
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

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/mtls"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

type deviceFixtureAuthority struct {
	expected devicePayload
	calls    atomic.Int32
}

func (a *deviceFixtureAuthority) Authorize(_ context.Context, id uuid.UUID, hash, device, family string, max int) (contract.HWIDCheck, error) {
	a.calls.Add(1)
	if id != a.expected.UserID || hash != a.expected.TokenHash || family != a.expected.Family || max != 5 {
		return contract.HWIDCheck{}, users.ErrHWIDUnauthorized
	}
	limit := int32(1)
	result := contract.HWIDCheck{Status: "allowed", Active: 1, Limit: &limit}
	if device != a.expected.HWID {
		result.Status = "denied"
	} else {
		result.Touched = true
	}
	return result, nil
}

func deviceTestCredentials(t *testing.T) (settings.Sub, settings.Sub) {
	dir := t.TempDir()
	write := func(name, kind string, b []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: b}), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	caPub, caKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, caPub, caKey)
	if err != nil {
		t.Fatal(err)
	}
	root := write("ca.pem", "CERTIFICATE", der)
	issue := func(name string, usage x509.ExtKeyUsage) settings.Sub {
		t.Helper()
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		cert := &x509.Certificate{SerialNumber: big.NewInt(10 + int64(usage)), NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, ExtKeyUsage: []x509.ExtKeyUsage{usage}, KeyUsage: x509.KeyUsageDigitalSignature, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}}
		data, err := x509.CreateCertificate(rand.Reader, cert, ca, pub, caKey)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return settings.Sub{CAFile: root, CertFile: write(name+".crt", "CERTIFICATE", data), KeyFile: write(name+".key", "PRIVATE KEY", raw)}
	}
	return issue("server", x509.ExtKeyUsageServerAuth), issue("client", x509.ExtKeyUsageClientAuth)
}
func TestDeviceAuthorityMutualTLS(t *testing.T) {
	serverCfg, clientCfg := deviceTestCredentials(t)
	var err error
	p := devicePayload{UserID: uuid.New(), TokenHash: strings.Repeat("a", 64), HWID: "phone", Family: "test"}
	authority := &deviceFixtureAuthority{expected: p}
	mux := http.NewServeMux()
	mux.Handle(devicePath, deviceHandler(authority, 5))
	srv := httptest.NewUnstartedServer(mux)
	srv.TLS, err = mtls.Server(serverCfg.CertFile, serverCfg.KeyFile, serverCfg.CAFile)
	if err != nil {
		t.Fatal(err)
	}
	srv.StartTLS()
	defer srv.Close()
	client, err := subClient(clientCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	endpoint := srv.URL + devicePath
	unauth := client.Transport.(*http.Transport).Clone()
	unauth.TLSClientConfig.Certificates = nil
	defer unauth.CloseIdleConnections()
	if _, err := askDevice(t.Context(), &http.Client{Transport: unauth}, endpoint, p); !errors.Is(err, errDeviceOffline) || authority.calls.Load() != 0 {
		t.Fatal("anonymous request reached authority")
	}
	for _, want := range []struct {
		status  string
		touched bool
	}{{status: "allowed", touched: true}, {status: "denied"}} {
		got, err := askDevice(t.Context(), client, endpoint, p)
		if err != nil || got.Status != want.status || got.Active != 1 || got.Limit == nil || *got.Limit != 1 || got.Touched != want.touched {
			t.Fatalf("bad %s response", want.status)
		}
		p.HWID = "laptop"
	}
	p.TokenHash = strings.Repeat("b", 64)
	if _, err := askDevice(t.Context(), client, endpoint, p); !errors.Is(err, users.ErrHWIDUnauthorized) || authority.calls.Load() != 3 {
		t.Fatal("unexpected token refusal")
	}
}
