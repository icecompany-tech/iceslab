package server

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestUnsupportedGRERefusesLegacyFallback(t *testing.T) {
	store := filepath.Join(t.TempDir(), "inbounds.json")
	core := &cascadeCore{fakeCore: fakeCore{name: "vless", engine: "xray", running: true}}
	s, _ := newGeoServer(t, store, core)
	legacy := []byte(`{"cascade":{"engine":"xray","fragments":{"outbounds":[]}},"inbounds":[]}`)
	if rr := do(s, http.MethodPost, "/applyInbounds", legacy, nil); rr.Code != http.StatusOK {
		t.Fatalf("legacy push: %d %s", rr.Code, rr.Body)
	}
	previous, err := os.ReadFile(store)
	if err != nil {
		t.Fatal(err)
	}
	count := len(core.got)
	if count == 0 {
		t.Fatal("control legacy cascade did not reach the adapter")
	}
	body := []byte(`{
		"inbounds": [],
		"cascade": {"engine":"xray","fragments":{"outbounds":[{"tag":"unexpected-direct"}]}},
		"chain": {"engine":"singbox","config":{},"greTunnels":[{
			"linkId":"12111111-1111-4111-8111-111111111111","revision":"17","iface":"gre-l3",
			"localOuter":"198.51.100.2","remoteOuter":"198.51.100.3",
			"localInnerCidr":"172.23.197.1/32","remoteInner":"172.23.197.2","mtu":1400
		}]}
	}`)
	rr := do(s, http.MethodPost, "/applyInbounds", body, nil)
	var problem dto.ErrorResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &problem); err != nil {
		t.Fatal(err)
	}
	if rr.Code != http.StatusConflict || problem.Error != "GRE_UNSUPPORTED" || len(core.got) != count {
		t.Fatalf("GRE reached the legacy path: status=%d error=%s calls=%d", rr.Code, problem.Error, len(core.got))
	}
	after, err := os.ReadFile(store)
	if err != nil || !bytes.Equal(previous, after) {
		t.Fatalf("refused GRE changed the saved push: %v", err)
	}
}

func TestStoredGRERefusesLegacyFallback(t *testing.T) {
	store := filepath.Join(t.TempDir(), "inbounds.json")
	req := dto.ApplyInboundsRequest{
		Inbounds: []dto.InboundDto{{ID: "synthetic", Protocol: dto.ProtocolXray, Port: 24443}},
		Cascade:  &dto.NodeCascade{Engine: "xray", Fragments: json.RawMessage(`{"outbounds":[]}`)},
		Chain: &dto.NodeChain{GRETunnels: []dto.ChainGRETunnel{
			{LinkID: "12111111-1111-4111-8111-111111111111", Revision: "17"},
		}},
	}
	if err := writePushStore(store, req); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(store)
	if err != nil {
		t.Fatal(err)
	}
	core := &cascadeCore{fakeCore: fakeCore{name: "vless", engine: "xray", running: true}}
	s, _ := newGeoServer(t, store, core)
	oldAllow := fwAllow
	t.Cleanup(func() { fwAllow = oldAllow })
	ensured := 0
	fwAllow = func(context.Context, *slog.Logger, int, string) { ensured++ }
	s.ensureFirewallFromStore(t.Context())
	s.restoreFromStore(t.Context())
	after, err := os.ReadFile(store)
	if err != nil || !bytes.Equal(before, after) || len(core.got) != 0 || ensured != 0 {
		t.Fatalf("restore changed the GRE push, added ingress or delivered legacy cascade: adapter=%d firewall=%d err=%v", len(core.got), ensured, err)
	}
}
