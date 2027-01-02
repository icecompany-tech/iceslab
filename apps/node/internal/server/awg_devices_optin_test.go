package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/amneziawg"
)

func TestAWGDevicesOptInConfig(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	profile, binding := uuid.MustParse(awgHTTPProfile), uuid.MustParse(awgHTTPBinding)
	cfg := amneziawg.Config{Inbound: amneziawg.InboundConfig{Interface: "awg0"}, ConfigPath: filepath.Join(t.TempDir(), "awg0.conf")}
	if _, err := NewAWGDevicesConfig(profile, binding, cfg, logger); !errors.Is(err, errAWGDevicesOptIn) {
		t.Fatal("a legacy adapter could be installed for AWG devices")
	}
	cfg.MultiDevice = true
	for _, ids := range [][2]uuid.UUID{{uuid.Nil, binding}, {profile, uuid.Nil}} {
		if _, err := NewAWGDevicesConfig(ids[0], ids[1], cfg, logger); !errors.Is(err, errAWGDevicesOptIn) {
			t.Fatal("an incomplete scope could create an AWG devices adapter")
		}
	}
	opt, err := NewAWGDevicesConfig(profile, binding, cfg, logger)
	if err != nil {
		t.Fatal(err)
	}
	pld, _ := shutdownTLS(t)
	base := Config{Logger: logger, Payload: pld, AWGDevices: opt, Adapters: []core.CoreAdapter{opt.Adapter()}}
	badPin := *pld
	badPin.PanelClientFingerprint = "invalid"
	for label, change := range map[string]func(*Config){
		"unregistered": func(cfg *Config) { cfg.Adapters = nil },
		"wrong instance": func(cfg *Config) {
			cfg.Adapters = []core.CoreAdapter{amneziawg.New(amneziawg.Config{ConfigPath: filepath.Join(t.TempDir(), "other.conf")}, logger)}
		},
		"ambiguous": func(cfg *Config) { cfg.Adapters = []core.CoreAdapter{opt.Adapter(), opt.Adapter()} },
		"zero adapter": func(cfg *Config) {
			cfg.AWGDevices = &AWGDevicesConfig{ProfileID: profile, BindingID: binding}
		},
		"incomplete scope": func(cfg *Config) {
			incomplete := *opt
			incomplete.BindingID = uuid.Nil
			cfg.AWGDevices = &incomplete
		},
		"invalid pin": func(cfg *Config) { cfg.Payload = &badPin },
	} {
		t.Run(label, func(t *testing.T) {
			probe := base
			change(&probe)
			if s, err := New(probe); s != nil || !errors.Is(err, errAWGDevicesOptIn) {
				t.Fatal("invalid AWG devices opt-in did not fail closed")
			}
		})
	}
}

func TestAWGDevicesOptInRoutesMTLS(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	pld, trusted := shutdownTLS(t)
	other, wrongClient := shutdownTLS(t)
	pld.CACertPem += other.CACertPem
	wrongClient.RootCAs = trusted.RootCAs
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(pld.CACertPem)) {
		t.Fatal("invalid test CA pool")
	}
	wrongLeaf, err := x509.ParseCertificate(wrongClient.Certificates[0].Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wrongLeaf.Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Fatal("wrong-pin test certificate is not otherwise trusted for mTLS")
	}
	profile, binding := uuid.MustParse(awgHTTPProfile), uuid.MustParse(awgHTTPBinding)
	path := filepath.Join(t.TempDir(), "awg0.conf")
	opt, err := NewAWGDevicesConfig(profile, binding, amneziawg.Config{
		Inbound: amneziawg.InboundConfig{Interface: "awg0"}, ConfigPath: path, MultiDevice: true,
	}, logger)
	if err != nil {
		t.Fatal(err)
	}
	adapter := opt.Adapter()
	inbound := []byte(`{"inboundId":"` + awgHTTPBinding + `","serverPrivateKey":"` + awgHTTPTestKey(0) + `","subnet":"10.66.66.0/24","obfuscation":{"jc":4,"jmin":40,"jmax":70,"h1":100,"h2":200,"h3":300,"h4":400}}`)
	if err := adapter.ApplyInbound(51820, inbound); err != nil {
		t.Fatal("configure synthetic AWG binding")
	}
	base := Config{Logger: logger, Payload: pld, Adapters: []core.CoreAdapter{adapter}}
	devices := awgHTTPTestDevices()
	devices[0]["allowedIp"] = "10.66.66.42"
	body := awgHTTPTestBodyForAdapter(t, adapter, awgHTTPProfile, awgHTTPBinding, 1, devices)
	post := func(url string, clientTLS *tls.Config, body []byte) (int, []byte, error) {
		t.Helper()
		tr := &http.Transport{TLSClientConfig: clientTLS, DisableKeepAlives: true}
		defer tr.CloseIdleConnections()
		client := &http.Client{Transport: tr, Timeout: 3 * time.Second}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url+awgDevicesReconcilePath, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, nil, err
		}
		data, err := io.ReadAll(resp.Body)
		return resp.StatusCode, data, errors.Join(err, resp.Body.Close())
	}
	check := func(url string, body []byte, want int) []byte {
		t.Helper()
		status, data, err := post(url, trusted, body)
		if err != nil || status != want {
			t.Fatalf("status = %d, want %d (error: %v)", status, want, err)
		}
		return data
	}
	check(startAWGDevicesTestServer(t, base), body, http.StatusNotFound)
	base.AWGDevices = opt
	url := startAWGDevicesTestServer(t, base)
	// New captured the original scope. Caller mutations cannot change the route.
	opt.ProfileID = uuid.MustParse(awgHTTPDefault)
	if status, _, err := post(url, wrongClient, body); status != 0 || err == nil {
		t.Fatal("a different trusted leaf reached the AWG devices handler")
	}
	check(url, awgHTTPTestBody(t, awgHTTPDefault, awgHTTPBinding, 1, devices), http.StatusForbidden)
	check(url, awgHTTPTestBody(t, awgHTTPProfile, awgHTTPDefault, 1, devices), http.StatusForbidden)
	check(url, awgHTTPTestBody(t, awgHTTPProfile, awgHTTPBinding, 1, devices), http.StatusConflict)
	assertPeer := func(want bool) {
		t.Helper()
		config, err := os.ReadFile(path)
		if err != nil || bytes.Contains(config, []byte("PublicKey = "+devices[0]["publicKey"])) != want ||
			bytes.Contains(config, []byte("AllowedIPs = 10.66.66.42/32")) != want {
			t.Fatal("unexpected synthetic peer configuration")
		}
	}
	assertACK := func(raw []byte, version int64) {
		t.Helper()
		var got awgDevicesReceipt
		digest := sha256.Sum256(raw)
		data := check(url, raw, http.StatusOK)
		if err := json.Unmarshal(data, &got); err != nil || !got.OK || got.UserID.String() != awgHTTPUser ||
			got.ProfileID != profile || got.BindingID != binding || got.Version != version || got.Digest != hex.EncodeToString(digest[:]) {
			t.Fatal("invalid AWG device ACK")
		}
	}
	assertPeer(false)
	assertACK(body, 1)
	assertPeer(true)
	assertACK(awgHTTPTestBody(t, awgHTTPProfile, awgHTTPBinding, 2, []map[string]string{}), 2)
	assertPeer(false)
	check(url, body, http.StatusConflict)
}

func startAWGDevicesTestServer(t *testing.T, cfg Config) string {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	cfg.Host, cfg.Port, err = net.SplitHostPort(addr)
	if err := errors.Join(err, ln.Close()); err != nil {
		t.Fatal(err)
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	var runErr error
	go func() {
		defer close(done)
		runErr = s.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
			if runErr != nil {
				t.Errorf("test node stopped: %v", runErr)
			}
		case <-time.After(6 * time.Second):
			t.Error("test node did not stop")
		}
	})
	deadline := time.Now().Add(3 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp4", addr, 100*time.Millisecond)
		if err == nil {
			if err := conn.Close(); err != nil {
				t.Fatal(err)
			}
			return "https://" + addr
		}
		select {
		case <-done:
			t.Fatalf("test node failed to start: %v", runErr)
		case <-time.After(10 * time.Millisecond):
			if time.Now().After(deadline) {
				t.Fatal("test node did not listen on loopback")
			}
		}
	}
}
