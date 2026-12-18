package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/certstore"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestStartupWithoutGREStillRestoresInboundsAndAWGWithdrawal(t *testing.T) {
	// Use fake adapters, an isolated certificate directory, and no host tools.
	t.Setenv("PATH", t.TempDir())
	t.Run("legacy inbound array", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "inbounds.json")
		const legacy = `[{"id":"i1","name":"reality","protocol":"xray","port":0,"config":{}}]`
		if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
			t.Fatal(err)
		}
		adapter := &recordingCore{fakeCore: fakeCore{name: "xray", engine: "xray", running: true}}
		runStartupWithoutGRE(t, path, adapter)
		if len(adapter.appliedPorts) != 1 || len(adapter.retained) != 1 {
			t.Fatal("startup did not apply and reconcile the legacy inbound")
		}
	})
	for _, tc := range []struct {
		name string
		keep bool
	}{
		{"AWG remove last", false},
		{"AWG keep one", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireDurableRevisionFS(t)
			path := filepath.Join(t.TempDir(), "inbounds.json")
			first := inboundFor("amneziawg", "amneziawg")
			second := first
			second.ID, second.Port = "retained", first.Port+1
			pending := storeFile{ApplyInboundsRequest: dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{first}},
				AWGRetirementPending: true, AWGRetiringBindings: map[string]bool{first.ID: true}}
			var want []string
			if tc.keep {
				pending.Inbounds = append(pending.Inbounds, second)
				want = []string{second.ID}
			}
			if err := writeStored(path, pending); err != nil {
				t.Fatal(err)
			}
			adapter := &startupRetirementCore{retirementCore: retirementCore{fakeAdapter: fakeAdapter{name: "amneziawg", engine: "amneziawg"}}}
			runStartupWithoutGRE(t, path, adapter)
			st, err := readStored(path)
			if err != nil || st.AWGRetirementPending || len(st.AWGRetiringBindings) != 0 || !slices.Equal(adapter.started, want) {
				t.Fatalf("startup did not complete exactly the pending AWG withdrawal: %v", err)
			}
			if tc.keep {
				if len(adapter.applied) != 1 || adapter.applied[0].port != second.Port || !slices.Equal(adapter.kept, want) || len(st.Inbounds) != 1 || st.Inbounds[0].ID != second.ID {
					t.Fatal("startup applied or persisted the wrong AWG inbound")
				}
			} else if len(adapter.applied) != 0 || len(st.Inbounds) != 0 || adapter.idles != 1 {
				t.Fatal("startup reapplied the withdrawn AWG inbound")
			}
		})
	}
}

func runStartupWithoutGRE(t *testing.T, path string, adapter core.CoreAdapter) {
	t.Helper()
	logger := slog.New(slog.DiscardHandler)
	pld, clientTLS := shutdownTLS(t)
	certs, err := certstore.Open(certstore.Config{Dir: t.TempDir(), CACertPEM: pld.CACertPem,
		PayloadCertPEM: pld.NodeCertPem, PayloadKeyPEM: pld.NodeKeyPem, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	if err := StartStoredAdapter(ctx, adapter, path, logger); err != nil {
		t.Fatal(err)
	}
	gre, err := DetectGREStartup(ctx, "", "")
	if err != nil || gre != nil {
		t.Fatalf("disabled GRE startup returned a controller or error: %v", err)
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	host, port, err := net.SplitHostPort(address)
	if err := errors.Join(err, l.Close()); err != nil {
		t.Fatal(err)
	}
	srv, err := New(Config{GRE: gre, Host: host, Port: port, Logger: logger, Payload: pld, Certs: certs,
		InboundsStorePath: path, Adapters: []core.CoreAdapter{adapter}})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("startup server shutdown: %v", err)
		}
	})
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{TLSClientConfig: clientTLS, DisableKeepAlives: true}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+address+"/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	var res *http.Response
	for {
		res, err = client.Do(req)
		if err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("management listener did not become reachable: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	defer res.Body.Close()
	var health map[string]json.RawMessage
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&health) != nil ||
		health["greTunnelV1"] != nil || health["greApplyV1"] != nil {
		t.Fatalf("unexpected health from startup without GRE, status=%d", res.StatusCode)
	}
}
