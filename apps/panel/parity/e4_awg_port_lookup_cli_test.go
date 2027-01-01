package parity_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
)

type portLookupLifecycle struct{ start, stop func() }

// Run the actual CLI in the isolated PostgreSQL namespace. The Unix
// bridge relays opaque TLS records only. No key is shared with the relay.
func startPortLookupCLI(t *testing.T, ctx context.Context, dir string, pki greR2PKI, lifecycle *portLookupLifecycle) (func(context.Context, []byte, uuid.UUID) error, func()) {
	t.Helper()
	links, e := net.Interfaces()
	exe, err := os.Executable()
	if e != nil || len(links) != 1 || links[0].Flags&net.FlagLoopback == 0 || links[0].Flags&net.FlagUp == 0 || err != nil || filepath.Base(exe) != "panel.test" {
		t.Fatal("isolated panel command required")
	}
	scratch := t.TempDir()
	write := func(name, value string) string {
		path := filepath.Join(scratch, name)
		if os.WriteFile(path, []byte(value), 0600) != nil {
			t.Fatal("private CLI material")
		}
		return path
	}
	cert := greR2IssueCertificate(t, &pki.ca, x509.ExtKeyUsageServerAuth)
	pin := sha256.Sum256(cert.cert.Raw)
	address, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal("private lookup address")
	}
	addr := address.Addr().String()
	if address.Close() != nil {
		t.Fatal("release lookup address")
	}
	env := []string{
		"PGUSER=" + os.Getenv("PGUSER"), "PGPASSWORD=" + os.Getenv("PGPASSWORD"),
		"ICESLAB_STAND_DATABASE_URL=" + os.Getenv("ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL"),
		"ICESLAB_AWG_PORT_LOOKUP_LISTEN=" + addr,
		"ICESLAB_AWG_PORT_LOOKUP_CERT_FILE=" + write("server.crt", cert.certPEM),
		"ICESLAB_AWG_PORT_LOOKUP_KEY_FILE=" + write("server.key", cert.keyPEM),
		"ICESLAB_AWG_PORT_LOOKUP_CLIENT_CA_FILE=" + write("clients.crt", pki.ca.certPEM),
	}
	foreign, e := tls.X509KeyPair([]byte(pki.panel.certPEM), []byte(pki.panel.keyPEM))
	if e != nil {
		t.Fatal("lookup control certificate")
	}
	roots := x509.NewCertPool()
	roots.AddCert(pki.ca.cert)
	cfg := &tls.Config{ServerName: "127.0.0.1", RootCAs: roots, MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{foreign}}
	var stopProcess func()
	starts := 0
	lifecycle.start = func() {
		t.Helper()
		if stopProcess != nil {
			t.Fatal("lookup CLI already running")
		}
		child, cancel := context.WithCancel(ctx)
		cmd := exec.CommandContext(child, filepath.Join(filepath.Dir(exe), "iceslab"), "awg-port-lookup")
		cmd.Env = env
		var logs bytes.Buffer
		cmd.Stdout = &logs
		cmd.Stderr = &logs
		if cmd.Start() != nil {
			cancel()
			t.Fatal("start lookup CLI")
		}
		done := make(chan struct{})
		var result error
		go func() { result = cmd.Wait(); close(done) }()
		t.Cleanup(func() { cancel(); <-done })
		stopProcess = func() {
			defer cancel()
			if cmd.Process.Signal(syscall.SIGTERM) != nil {
				t.Error("signal lookup CLI")
				return
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("lookup CLI drain timeout")
				return
			}
			if result != nil || logs.Len() != 0 {
				t.Error("lookup CLI abnormal shutdown")
			}
		}
		ready, stop := context.WithTimeout(child, 5*time.Second)
		defer stop()
		tick := time.NewTicker(15 * time.Millisecond)
		defer tick.Stop()
		for {
			conn, e := (&tls.Dialer{Config: cfg}).DialContext(ready, "tcp", addr)
			if e == nil {
				state := conn.(*tls.Conn).ConnectionState()
				conn.Close()
				if len(state.PeerCertificates) == 0 || !cert.cert.Equal(state.PeerCertificates[0]) {
					t.Fatal("unexpected CLI certificate")
				}
				break
			}
			select {
			case <-tick.C:
			case <-ready.Done():
				t.Fatal("lookup CLI not ready")
			case <-done:
				t.Fatal("lookup CLI exited")
			}
		}
		// Enforce mTLS before HTTP, including on malformed or off-route bodies.
		req, e := http.NewRequestWithContext(ready, "POST", "https://"+addr+"/v1/awg/ports/lookup", nil)
		if e != nil {
			t.Fatal("anonymous probe")
		}
		anon := cfg.Clone()
		anon.Certificates = nil
		if res, e := (&http.Transport{TLSClientConfig: anon, DisableKeepAlives: true}).RoundTrip(req); e == nil {
			res.Body.Close()
			t.Fatal("anonymous client reached HTTP")
		}
		starts++
	}
	lifecycle.stop = func() {
		t.Helper()
		if stopProcess == nil {
			t.Fatal("lookup CLI not running")
		}
		stopProcess()
		stopProcess = nil
		if conn, e := net.DialTimeout("tcp", addr, 300*time.Millisecond); e == nil {
			conn.Close()
			t.Fatal("lookup CLI still listening")
		} else if !errors.Is(e, syscall.ECONNREFUSED) {
			t.Fatal("lookup shutdown not confirmed")
		}
	}
	lifecycle.start()
	path := filepath.Join(dir, "lookup-cli.sock")
	ln, e := net.Listen("unix", path)
	if e != nil {
		t.Fatal("lookup CLI bridge")
	}
	if os.Chmod(path, 0600) != nil {
		ln.Close()
		t.Fatal("private bridge mode")
	}
	var count, refused atomic.Int32
	var group sync.WaitGroup
	group.Add(1)
	go func() {
		defer group.Done()
		for {
			client, e := ln.Accept()
			if e != nil {
				return
			}
			count.Add(1)
			group.Add(1)
			go func() {
				defer group.Done()
				defer client.Close()
				server, e := net.DialTimeout("tcp", addr, time.Second)
				if e != nil {
					if errors.Is(e, syscall.ECONNREFUSED) {
						refused.Add(1)
					}
					return
				}
				defer server.Close()
				until := time.Now().Add(2 * time.Second)
				client.SetDeadline(until)
				server.SetDeadline(until)
				sent := make(chan struct{})
				go func() { _, _ = io.Copy(server, client); close(sent) }()
				_, _ = io.Copy(client, server)
				client.Close()
				<-sent
			}()
		}
	}()
	t.Cleanup(func() { ln.Close(); group.Wait() })
	writeE4BridgeFile(t, filepath.Join(dir, "lookup-cli.sha"), hex.EncodeToString(pin[:]))
	check := func(ctx context.Context, body []byte, nonce uuid.UUID) error {
		raw := bytes.Replace(body, []byte(nonce.String()), []byte(uuid.NewString()), 1)
		req, e := http.NewRequestWithContext(ctx, "POST", "https://"+addr+"/v1/awg/ports/lookup", bytes.NewReader(raw))
		if e != nil {
			return e
		}
		req.Header.Set("Content-Type", "application/json")
		res, e := (&http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true}).RoundTrip(req)
		if e != nil {
			return e
		}
		defer res.Body.Close()
		if b, e := io.ReadAll(io.LimitReader(res.Body, 1)); e != nil || len(b) != 0 || res.StatusCode != 409 {
			return io.ErrUnexpectedEOF
		}
		return nil
	}
	return check, func() {
		ln.Close()
		group.Wait()
		if stopProcess != nil {
			stopProcess()
		}
		if t.Failed() {
			return
		}
		valid := count.Load() == 51 && refused.Load() == 1 && starts == 2
		if sessionLossLab() {
			prior := affirmativeBeforeLoss(t)
			if prior == 4 || prior == 6 && !openLossLab() {
				prior--
			} // No further lookup after the last closed response.
			valid = count.Load() == int32(51+prior) && refused.Load() == 0 && starts == 1
		}
		if !valid {
			t.Fatalf("lookup CLI relays=%d refusals=%d starts=%d", count.Load(), refused.Load(), starts)
		}
		writeE4BridgeMarker(t, filepath.Join(dir, "lookup-cli.checked"))
	}
}
