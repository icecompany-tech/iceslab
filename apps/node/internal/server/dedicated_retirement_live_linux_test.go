//go:build linux

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/xray"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestLiveDedicatedOrdinaryRetirement(t *testing.T) {
	if os.Getenv("ICESLAB_E4_DEDICATED_RECOVERY") != "1" || os.Getenv("ICESLAB_DIRECT_PRODUCT_LIVE") != "1" {
		t.Skip("opt-in: needs dedicated recovery and the isolated Xray fixture")
	}
	binary := directProductCore(t)
	recordFirewall(t)

	dir := t.TempDir()
	storePath := filepath.Join(dir, "inbounds.json")
	nodeID, binding := uuid.NewString(), uuid.NewString()
	const listen = "127.0.0.1:443"
	logger := slog.New(slog.DiscardHandler)
	xrayConfig := xray.Config{BinaryPath: binary, ConfigPath: filepath.Join(dir, "server.json"),
		Inbound: xray.InboundConfig{ListenHost: "127.0.0.1", ApiPort: revisionTCPPort(t)}}
	var generation string
	newNode := func() (*Server, *xray.Adapter) {
		t.Helper()
		a := xray.New(xrayConfig, logger)
		if a.CoreVersion() != "26.3.27" {
			t.Fatal("expected pinned Xray 26.3.27")
		}
		t.Cleanup(func() {
			if a.Stop(context.Background()) != nil {
				t.Error("cannot stop isolated Xray")
			}
		})
		s := newServerWith(t, a)
		s.cfg.Payload.NodeID = nodeID
		inventory, err := addressinventory.New(nodeID, "")
		if err != nil || inventory == nil {
			t.Fatal("cannot initialize isolated inventory")
		}
		next := inventory.RetirementGeneration()
		if id, err := uuid.Parse(next); err != nil || id == uuid.Nil || next == generation {
			t.Fatal("restoring the same node requires a new inventory generation")
		}
		generation = next
		s.cfg.AddressInventory = inventory
		s.cfg.InboundsStorePath = storePath
		s.revisions = newUserRevisionStore(storePath)
		s.cfg.AWGAbsent = func() bool { return true }
		return s, a
	}
	serve := func(s *Server) *httptest.Server {
		t.Helper()
		agent := httptest.NewServer(s.routes())
		t.Cleanup(agent.Close)
		agent.Client().Timeout = 15 * time.Second
		return agent
	}
	request := func(agent *httptest.Server, method, path string, body any, status int, reply any) time.Time {
		t.Helper()
		var raw []byte
		if body != nil {
			raw = entryJSON(body)
		}
		req, err := http.NewRequestWithContext(t.Context(), method, agent.URL+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal("cannot create retirement fixture request")
		}
		res, err := agent.Client().Do(req)
		if err != nil {
			t.Fatal("retirement fixture request failed")
		}
		at := time.Now()
		decodeErr := json.NewDecoder(io.LimitReader(res.Body, 16<<10)).Decode(reply)
		closeErr := res.Body.Close()
		if res.StatusCode != status || decodeErr != nil || closeErr != nil {
			t.Fatalf("%s: expected a valid HTTP %d response, got %d", path, status, res.StatusCode)
		}
		if push, ok := body.(dto.ApplyInboundsRequest); ok {
			got := res.Header.Values("X-Iceslab-Retired")
			proof := res.Header.Values("X-Iceslab-Retired-Generation")
			if push.Inbounds != nil && len(push.Inbounds) == 0 {
				if len(got) != 1 || got[0] != "v1" || len(proof) != 1 || proof[0] != generation {
					t.Fatal("missing dedicated retirement receipt")
				}
			} else if len(got) != 0 || len(proof) != 0 {
				t.Fatal("unexpected retirement receipt on an active listener")
			}
		}
		return at
	}
	apply := func(agent *httptest.Server, inbounds []dto.InboundDto) time.Time {
		t.Helper()
		ack := dto.ApplyInboundsResponse{Applied: -1, Skipped: -1}
		at := request(agent, http.MethodPost, "/applyInbounds", dto.ApplyInboundsRequest{Inbounds: inbounds}, http.StatusOK, &ack)
		if !ack.OK || ack.Applied != len(inbounds) || ack.Skipped != 0 {
			t.Fatal("applyInbounds did not acknowledge the complete binding set")
		}
		return at
	}
	checkRetired := func(s *Server, agent *httptest.Server) {
		t.Helper()
		s.pushMu.RLock()
		accepted := len(s.accepted)
		s.pushMu.RUnlock()
		if accepted != 0 {
			t.Fatal("retired binding remains in the accepted set")
		}
		conn, err := net.DialTimeout("tcp4", listen, time.Second)
		if err == nil {
			_ = conn.Close()
			t.Fatal("retired VLESS listener still accepts TCP")
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			t.Fatal("could not confirm the absence of the retired TCP listener")
		}
		var health dto.HealthcheckResponse
		request(agent, http.MethodGet, "/healthz", nil, http.StatusOK, &health)
		if health.Status != "ok" || len(health.Cores) != 1 || health.Cores[0].Name != dto.ProtocolXray || health.Cores[0].Running {
			t.Fatal("management health was lost or still reports a running retired core")
		}
	}

	s, a := newNode()
	agent := serve(s)
	in := dto.InboundDto{ID: binding, Protocol: dto.ProtocolXray, Port: 443,
		Config: entryJSON(map[string]string{"subprotocol": "vless", "network": "raw", "security": "none", "inboundId": binding})}
	apply(agent, []dto.InboundDto{in})
	s.pushMu.RLock()
	accepted := len(s.accepted) == 1 && s.accepted[binding] == a
	s.pushMu.RUnlock()
	if !accepted || !a.Healthy() {
		t.Fatal("VLESS binding not accepted by live Xray")
	}
	saved, err := readStored(storePath)
	if err != nil || len(saved.Inbounds) != 1 || saved.Inbounds[0].ID != binding {
		t.Fatal("initial VLESS binding was not persisted")
	}
	client, userID := bridgeOrdinaryClient(t, s, binary, binding)
	flow := openBridgeStream(t, client, "127.0.0.1")
	flow.BeforeWithdrawal(t)
	if t.Failed() {
		return
	}
	ackAt := apply(agent, []dto.InboundDto{})
	// The ordinary grant has no lease deadline. This bound belongs to the
	// test only; the stream itself has no client timeout.
	flow.CheckClosed(t, ackAt, ackAt.Add(4*time.Second))
	checkRetired(s, agent)
	saved, err = readStored(storePath)
	if err != nil || len(saved.bootPush().Inbounds) != 0 {
		t.Fatal("retirement was not persisted")
	}

	agent.Close()
	if a.Stop(t.Context()) != nil {
		t.Fatal("cannot stop the first isolated Xray adapter")
	}
	restored, next := newNode()
	if err := StartStoredAdapter(t.Context(), next, storePath, logger); err != nil {
		t.Fatal("cannot start the restored Xray adapter")
	}
	restored.restoreFromStore(t.Context())
	restartedAgent := serve(restored)
	checkRetired(restored, restartedAgent)
	// Re-acknowledge the empty roster with this agent's own generation.
	apply(restartedAgent, []dto.InboundDto{})
	checkRetired(restored, restartedAgent)
	replay := reconcileRequest{UserID: userID, Revision: 1, Add: entryJSON(dto.AddUserRequest{
		UserID: userID, Username: "ordinary", InboundIDs: &[]string{binding},
		Credentials: dto.ProtocolCredentials{XrayUUID: userID},
	})}
	var refusal dto.ErrorResponse
	request(restartedAgent, http.MethodPost, "/reconcileUser", replay, http.StatusServiceUnavailable, &refusal)
	if refusal.Error != "ADAPTER_FAILED" {
		t.Fatal("ordinary grant replay did not refuse the retired binding")
	}
	checkRetired(restored, restartedAgent)
}
