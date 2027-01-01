package server

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/xray"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
	"github.com/icecompany-tech/iceslab/apps/node/internal/payload"
)

func TestXHTTPRestoreRejectsLegacyTimeoutUntilCorrectedPush(t *testing.T) {
	const id = "dddddddd-4444-4000-8000-000000000004"
	store := filepath.Join(t.TempDir(), "push.json")
	push := func(timeout int) dto.ApplyInboundsRequest {
		t.Helper()
		cfg, err := json.Marshal(map[string]any{
			"inboundId": id, "network": "xhttp", "security": "none", "subprotocol": "vless",
			"tcpUserTimeout": timeout, "tcpKeepAliveIdle": 120, "tcpKeepAliveInterval": 30,
		})
		if err != nil {
			t.Fatal(err)
		}
		// A legacy zero port skips firewall setup. The adapter renders its
		// configured port in a file, with no binary or listening socket.
		return dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{{
			ID: id, Name: "xhttp-test", Protocol: "xray", Port: 0, Config: cfg,
		}}}
	}
	old := push(15000)
	if err := writePushStore(store, old); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	boot := func() (*Server, *xray.Adapter, string) {
		t.Helper()
		// A different empty output directory on each boot proves that a
		// previous core's rendered file cannot stand in for a fresh restore.
		config := filepath.Join(t.TempDir(), "xray.json")
		adapter := xray.New(xray.Config{
			ConfigPath: config,
			Inbound:    xray.InboundConfig{ListenHost: "127.0.0.1", ListenPort: 9443, ApiPort: 18080},
		}, logger)
		server, err := New(Config{Logger: logger, Payload: &payload.Payload{}, Adapters: []core.CoreAdapter{adapter}, InboundsStorePath: store})
		if err != nil {
			t.Fatal(err)
		}
		server.restoreFromStore(t.Context())
		return server, adapter, config
	}

	first, adapter, path := boot()
	if first.accepted[id] != nil || adapter.Provisioned() || len(first.eligibleRoster(old.Inbounds).ids) != 0 {
		t.Fatal("legacy XHTTP timeout was admitted")
	}
	if !bytes.Contains(logs.Bytes(), []byte("sockopt.tcpUserTimeout")) {
		t.Fatal("restore did not identify the invalid XHTTP option")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("rejected restore published a config")
	}

	corrected := push(120000)
	body, err := json.Marshal(corrected)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/applyInbounds", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	first.handleApplyInbounds(response, req)
	if got := response.Header().Values("X-IceSlab-Xray-Sockopt"); len(got) != 1 || got[0] != "v1" {
		t.Error("missing Xray socket renderer receipt")
	}
	var ack dto.ApplyInboundsResponse
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &ack) != nil || !ack.OK || ack.Applied != 1 || ack.Skipped != 0 {
		t.Fatalf("corrected push was not fully acknowledged, status %d", response.Code)
	}
	check := func(server *Server, adapter *xray.Adapter, config string) {
		t.Helper()
		roster := server.eligibleRoster(corrected.Inbounds)
		if server.accepted[id] != adapter || !adapter.Provisioned() || len(roster.ids) != 1 || roster.ids[0] != id {
			t.Fatal("corrected XHTTP inbound missing from the accepted roster")
		}
		data, err := os.ReadFile(config)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Inbounds []struct {
				Port   int
				Stream struct {
					Network string
					Sockopt map[string]int
				} `json:"streamSettings"`
			}
		}
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, in := range doc.Inbounds {
			if in.Stream.Network != "xhttp" {
				continue
			}
			count++
			options := in.Stream.Sockopt
			if in.Port != 9443 || options["tcpUserTimeout"] != 120000 || options["tcpKeepAliveIdle"] != 120 || options["tcpKeepAliveInterval"] != 30 {
				t.Fatal("restored server socket options differ from the corrected push")
			}
		}
		if count != 1 {
			t.Fatalf("got %d XHTTP inbounds, want one", count)
		}
	}
	check(first, adapter, path)
	check(boot())
}
