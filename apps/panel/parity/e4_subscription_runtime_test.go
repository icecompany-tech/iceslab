package parity_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

func withE4SubscriptionRuntime(t *testing.T, run func(productAccessOperator)) {
	t.Helper()
	withE4SubAndScheduler(t, false, run)
}

func withE4SubAndScheduler(t *testing.T, awgScheduler bool, run func(productAccessOperator)) {
	t.Helper()
	withE4SubConfiguration(t, awgScheduler, nil, run)
}

func withE4SubConfiguration(t *testing.T, awgScheduler bool, migration *settings.HappMigration, run func(productAccessOperator)) {
	t.Helper()
	serverCert, clientCert := e4SubscriptionTLS(t)
	snapshotListen := e4FreeAddress(t)
	subListen := e4FreeAddress(t)
	options := &productAccessOperatorOptions{
		awgScheduler: awgScheduler,
		restartAB:    awgScheduler && os.Getenv("ICESLAB_E4_AWG_AB_RESTART") == "1",
		snapshot: settings.SnapshotListener{
			Listen: snapshotListen, CertFile: serverCert.cert, KeyFile: serverCert.key, ClientCAFile: serverCert.ca,
		},
		sub: settings.Sub{
			HappMigration:        migration,
			RequireProductAccess: true, JournalCapacity: 100, TrustProxyHops: 0, RateLimitIP: 1000, RateLimitToken: 1000,
			Listen: subListen, SnapshotURL: "https://" + snapshotListen + "/snapshot", CertFile: clientCert.cert, KeyFile: clientCert.key, CAFile: clientCert.ca,
			PublicOrigin: "http://" + subListen, PathPrefix: "/sub",
		},
	}
	if os.Getenv("ICESLAB_NO_ADS_PEAK") == "1" {
		if t.Name() != "TestE4NoAdsSquadPostgres" || os.Getenv("ICESLAB_NO_ADS_QUEUE_DIR") == "" {
			t.Fatal("peak requires the isolated queue fixture")
		}
		// Two synthetic tokens and one loopback IP share the entire arrival stream.
		options.sub.RateLimitIP, options.sub.RateLimitToken = 20000, 20000
		options.sub.JournalCapacity = settings.DefaultJournalCapacity
		// TMPDIR is an in-memory mount for test certificates. Keep the
		// journal on the runner's private, filesystem-backed volume.
		root := os.Getenv("ICESLAB_NO_ADS_SQUAD_DIR")
		if !filepath.IsAbs(root) || filepath.Join(root, "queue") != os.Getenv("ICESLAB_NO_ADS_QUEUE_DIR") {
			t.Fatal("peak fixture root")
		}
		options.sub.FetchJournalDir = filepath.Join(root, "peak-history")
	}
	withProductAccessOperatorOptions(t, options, func(f productAccessOperator) {
		if f.abPanel != nil {
			run(f)
			return
		}
		ctx, cancel := context.WithCancel(f.ctx)
		done := make(chan error, 1)
		go func() {
			done <- app.RunSub(ctx, f.sub, "e4-subscription", slog.New(slog.NewTextHandler(io.Discard, nil)))
		}()
		f.cleanup(func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Logf("sub cleanup: %v", err)
				}
			case <-time.After(15 * time.Second):
				t.Log("sub cleanup timed out")
			}
		})
		waitForSub(t, f)
		run(f)
	})
}

func waitForSub(t *testing.T, f productAccessOperator) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := f.client.Get("http://" + f.sub.Listen + "/-/live")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == 200 {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("sub listener did not become live")
}

type e4TLSFiles struct{ ca, cert, key string }

func e4SubscriptionTLS(t *testing.T) (e4TLSFiles, e4TLSFiles) {
	t.Helper()
	dir := t.TempDir()
	caPub, caKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal("generate subscription CA")
	}
	now := time.Now().UTC()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, caPub, caKey)
	if err != nil {
		t.Fatal("create subscription CA")
	}
	write := func(name string, data []byte, mode os.FileMode) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, mode); err != nil {
			t.Fatal("write subscription TLS file")
		}
		return path
	}
	caPath := write("ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600)
	issue := func(name string, usage x509.ExtKeyUsage, serial int64) e4TLSFiles {
		t.Helper()
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal("generate subscription identity")
		}
		cert := &x509.Certificate{SerialNumber: big.NewInt(serial), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{usage}, KeyUsage: x509.KeyUsageDigitalSignature, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}}
		der, err := x509.CreateCertificate(rand.Reader, cert, ca, pub, caKey)
		if err != nil {
			t.Fatal("create subscription identity")
		}
		keyDER, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal("marshal subscription key")
		}
		return e4TLSFiles{ca: caPath, cert: write(name+".crt", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600), key: write(name+".key", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600)}
	}
	return issue("server", x509.ExtKeyUsageServerAuth, 2), issue("client", x509.ExtKeyUsageClientAuth, 3)
}

func e4FreeAddress(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal("reserve loopback address")
	}
	defer ln.Close()
	return ln.Addr().String()
}
