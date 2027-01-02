//go:build linux

package singbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEmptySS2022BindingsKeepOnlyManagedListeners(t *testing.T) {
	held := []heldInbound{{id: "public", cfg: InboundConfig{ListenPort: 1090, Method: "2022-blake3-aes-128-gcm", ServerPSK: ssKey()}}}
	for _, tc := range []struct {
		ssm, tags string
		stats     bool
	}{
		{"", "with_quic", false},
		{"", "with_quic,with_v2ray_api", true},
		{"127.0.0.1:14001", "with_quic", false},
		{"127.0.0.1:14001", "with_quic,with_v2ray_api", false},
	} {
		ssm := tc.ssm
		a := &Adapter{protocol: "shadowsocks", cfg: Config{SSMListen: ssm, BinaryPath: taggedBinary(t, tc.tags)}}
		body, err := a.renderAll("", "", "127.0.0.1:14002", held, nil)
		if err != nil {
			t.Fatal(err)
		}
		var cfg sbConfig
		if err := json.Unmarshal(body, &cfg); err != nil {
			t.Fatal(err)
		}
		stats := cfg.Experimental != nil && cfg.Experimental.V2RayAPI != nil
		if stats != tc.stats {
			t.Fatalf("SSM=%q tags=%q stats=%t, want %t", ssm, tc.tags, stats, tc.stats)
		}
		if ssm == "" {
			if cfg.Inbounds == nil || len(cfg.Inbounds) != 0 {
				t.Fatal("expected no public listeners")
			}
		} else if len(cfg.Inbounds) != 1 || !cfg.Inbounds[0].Managed || len(cfg.Services) != 1 {
			t.Fatal("missing managed SSM listener/service")
		}
	}
}

func TestReconcileUserWaitsForSingboxAndRetriesRefusal(t *testing.T) {
	a, starts := countingAdapter(t)
	// The stub inbound was registered without an ID. Use its actual ID in the
	// desired scope so that the rendered config contains this synthetic user.
	id := "in1"
	a.mu.Lock()
	a.inbounds[id] = a.inbounds[""]
	delete(a.inbounds, "")
	a.mu.Unlock()
	u := user(8)
	u.TuicPassword = "refuse-me"
	if err := a.SetUserAccess(u, []string{id}, false); err == nil {
		t.Fatal("accepted deferred/refused change")
	}
	if err := a.SetUserAccess(u, []string{id}, true); err == nil {
		t.Fatal("accepted identical cache entry after refusal")
	}
	if n := startCount(starts); n != 1 {
		t.Fatalf("refused change restarted core %d times", n-1)
	}
	u.TuicPassword = "synthetic-ok"
	if err := a.SetUserAccess(u, []string{id}, true); err != nil {
		t.Fatal(err)
	}
	waitStarts(t, starts, 2)
	body, err := os.ReadFile(filepath.Join(filepath.Dir(starts), "config.json"))
	if err != nil || !strings.Contains(string(body), "synthetic-ok") {
		t.Fatal("successful update did not reach config")
	}
	if err := a.SetUserAccess(u, nil, false); err != nil {
		t.Fatal(err)
	}
	body, err = os.ReadFile(filepath.Join(filepath.Dir(starts), "config.json"))
	if err != nil || strings.Contains(string(body), "synthetic-ok") {
		t.Fatal("removed user still in config")
	}
}
