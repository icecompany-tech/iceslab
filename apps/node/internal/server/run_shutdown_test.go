package server

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/payload"
)

type shutdownAdapter struct {
	fakeAdapter
	entered chan struct{}
	release chan struct{}
}

func (a *shutdownAdapter) GetStats() (*core.Stats, error) {
	close(a.entered)
	<-a.release
	return &core.Stats{}, nil
}

// Use a fresh, directly trusted certificate for both ends of this loopback connection.
func shutdownTLS(t *testing.T) (*payload.Payload, *tls.Config) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	rawKey, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(cert)
	return &payload.Payload{
		CACertPem:              string(cert),
		NodeCertPem:            string(cert),
		NodeKeyPem:             string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: rawKey})),
		PanelClientFingerprint: fmt.Sprintf("%x", sha256.Sum256(der)),
	}, &tls.Config{
		RootCAs:      roots,
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
	}
}

func TestRunShutdownWithActiveHandler(t *testing.T) {
	t.Run("drain", func(t *testing.T) { checkRunShutdown(t, false) })
	t.Run("deadline", func(t *testing.T) {
		if testing.Short() {
			t.Skip("waits for the five-second HTTP shutdown deadline")
		}
		checkRunShutdown(t, true)
	})
}

func checkRunShutdown(t *testing.T, holdPastDeadline bool) {
	pld, clientTLS := shutdownTLS(t)
	adapter := &shutdownAdapter{entered: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(adapter.release) })
	defer release()

	// Run accepts an address, not a listener. Let the OS choose a loopback port.
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	host, port, err := net.SplitHostPort(addr)
	if err := errors.Join(err, l.Close()); err != nil {
		t.Fatal(err)
	}
	srv, err := New(Config{
		Host: host, Port: port, Logger: slog.New(slog.DiscardHandler),
		Payload: pld, Adapters: []core.CoreAdapter{adapter},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx) }()

	// Retry only the TCP dial while Run starts listening. Send exactly one request.
	var raw net.Conn
	startLimit := time.Now().Add(5 * time.Second)
	for {
		raw, err = net.DialTimeout("tcp4", addr, 200*time.Millisecond)
		if err == nil {
			break
		}
		select {
		case runErr := <-done:
			t.Fatalf("Run exited during startup: %v", runErr)
		case <-time.After(10 * time.Millisecond):
			if time.Now().After(startLimit) {
				t.Fatal(err)
			}
		}
	}
	clientTLS.ServerName = host
	conn := tls.Client(raw, clientTLS)
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(15 * time.Second)); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodGet, "https://"+addr+"/stats", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Close = true
	if err := req.Write(conn); err != nil {
		t.Fatal(err)
	}
	select {
	case <-adapter.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("request did not reach GetStats")
	}

	start := time.Now()
	cancel()
	if holdPastDeadline {
		select {
		case err := <-done:
			if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) < 5*time.Second {
				t.Fatalf("Run returned %v after %v with handler blocked", err, time.Since(start))
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Run did not return at shutdown deadline")
		}
	} else {
		// Wait for the listener to close so the assertion observes shutdown in progress.
		for {
			probe, err := net.DialTimeout("tcp4", addr, 200*time.Millisecond)
			if err != nil {
				break
			}
			probe.Close()
			if time.Since(start) > 3*time.Second {
				t.Fatal("listener still accepting connections")
			}
			time.Sleep(10 * time.Millisecond)
		}
		select {
		case err := <-done:
			t.Fatalf("Run returned before handler was released: %v", err)
		default:
		}
	}
	release()
	resp, err := http.ReadResponse(bufio.NewReader(conn), req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("stats response: status %d, read error %v", resp.StatusCode, err)
	}
	if !holdPastDeadline {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(7 * time.Second):
			t.Fatal("Run did not finish after handler returned")
		}
	}
}
