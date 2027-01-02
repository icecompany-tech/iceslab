package server

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core/xray"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

// A push that changes another core still carries the complete roster. Xray's
// effective inbound is unchanged, so it must not restart and drop VLESS
// sessions as a side effect of Hysteria's update.
func TestPushChangingAnotherCoreKeepsUnchangedXray(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("atomicfile directory fsync is unavailable in the Windows test sandbox")
	}
	var log bytes.Buffer
	x := xray.New(xray.Config{
		ConfigPath: filepath.Join(t.TempDir(), "xray.json"),
	}, slog.New(slog.NewTextHandler(&log, nil)))
	hy := &fakeAdapter{name: "hysteria", engine: "hysteria"}
	s := newServerWith(t, x, hy)
	xrayWire := json.RawMessage(`{"realityDest":"www.cloudflare.com:443","realityServerNames":["www.cloudflare.com"],"realityPrivateKey":"fake-private-key-for-testing","realityShortIds":["abc123"]}`)
	push := func(hysteriaCfg string) {
		t.Helper()
		a, failed, reasons := s.applyPush(context.Background(), dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{
			{ID: "xray-binding", Protocol: "xray", Config: xrayWire},
			{ID: "hysteria-binding", Protocol: "hysteria", Config: json.RawMessage(hysteriaCfg)},
		}})
		if failed != 0 || a != 2 {
			t.Fatalf("push applied=%d failed=%d reasons=%v", a, failed, reasons)
		}
	}

	push(`{"version":1}`)
	log.Reset()
	push(`{"version":2}`)
	if strings.Contains(log.String(), "config changed, regenerating and restarting") {
		t.Fatalf("a Hysteria-only change restarted Xray: %s", log.String())
	}
	if !strings.Contains(log.String(), "config unchanged, skipping restart") {
		t.Fatalf("Xray did not report an idempotent Apply: %s", log.String())
	}
}
