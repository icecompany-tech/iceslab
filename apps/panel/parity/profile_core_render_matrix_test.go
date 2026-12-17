package parity_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profilecreate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profileinput"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

// This is deliberately a synthetic coverage set. It is not the production
// profile inventory and must not be reported as the planned 131-profile set.
var profileCoreRenderCases = []struct {
	protocol, engine, subprotocol string
	config                        map[string]any
}{
	{protocol: "xray", engine: "xray", subprotocol: "vless", config: map[string]any{}},
	{protocol: "xray", engine: "xray", subprotocol: "trojan", config: map[string]any{}},
	{protocol: "xray", engine: "xray", subprotocol: "vmess", config: map[string]any{}},
	{protocol: "xray", engine: "xray", subprotocol: "socks", config: map[string]any{"security": "none", "network": "raw"}},
	{protocol: "xray", engine: "xray", subprotocol: "http", config: map[string]any{"security": "none", "network": "raw"}},
	{protocol: "xray", engine: "singbox", subprotocol: "vless", config: map[string]any{}},
	{protocol: "xray", engine: "singbox", subprotocol: "trojan", config: map[string]any{}},
	{protocol: "hysteria", engine: "hysteria", config: map[string]any{}},
	{protocol: "hysteria", engine: "singbox", config: map[string]any{}},
	{protocol: "amneziawg", engine: "native", config: map[string]any{"subnet": "10.66.0.0/24", "serverPrivateKey": "synthetic", "serverPublicKey": "synthetic", "obfuscation": map[string]any{}}},
	{protocol: "shadowsocks", engine: "xray", config: map[string]any{}},
	{protocol: "shadowsocks", engine: "singbox", config: map[string]any{}},
	{protocol: "shadowtls", engine: "singbox", config: map[string]any{}},
	{protocol: "tuic", engine: "singbox", config: map[string]any{}},
	{protocol: "anytls", engine: "singbox", config: map[string]any{}},
	{protocol: "naive", engine: "native", config: map[string]any{"hostname": "host.example", "tlsEmail": "user@example.org"}},
	{protocol: "mtproto", engine: "native", config: map[string]any{}},
	{protocol: "mieru", engine: "native", config: map[string]any{"mtu": 1400}},
}

func TestProfileCoreRenderMatrixUsesRealPreparationAndSubscriptionRenderer(t *testing.T) {
	validationPassed := 0
	validationFailed := 0
	renderAttempted := 0
	renderPassed := 0
	renderUnsupported := 0
	coreRunAttempted := 0
	coreRunSkipped := 0

	for _, tc := range profileCoreRenderCases {
		name := strings.Join([]string{tc.protocol, tc.engine, tc.subprotocol}, "/")
		t.Run(name, func(t *testing.T) {
			cfg := cloneProfileConfig(tc.config)
			if tc.subprotocol != "" {
				cfg["subprotocol"] = tc.subprotocol
			}
			body, err := json.Marshal(map[string]any{
				"name":     "synthetic",
				"protocol": tc.protocol,
				"config":   cfg,
				"engine":   engineField(tc.engine),
			})
			if err != nil {
				t.Fatal(err)
			}

			// Validation and normalization are the same production entry points
			// used before a profile is persisted.
			in, err := profileinput.Parse(body)
			if err != nil {
				validationFailed++
				t.Fatalf("production profile validation: %v", err)
			}
			rawConfig, err := json.Marshal(in.Config)
			if err != nil {
				validationFailed++
				t.Fatal(err)
			}
			prepared, err := profilecreate.PrepareEditedConfig(tc.protocol, in.Config, nil, false)
			if err != nil || prepared == nil || len(rawConfig) == 0 {
				validationFailed++
				t.Fatalf("production profile preparation: %v", err)
			}
			validationPassed++

			format, expectedCoreRender := coreRenderFormat(tc)
			if format == "" {
				renderUnsupported++
				t.Logf("render=SKIP reason=protocol has no synthetic core subscription renderer (%s)", tc.protocol)
			} else {
				renderAttempted++
				body, err := renderSyntheticProfile(tc, format)
				if err != nil {
					renderUnsupported++
					if expectedCoreRender {
						t.Fatalf("production %s render: %v", format, err)
					}
					t.Logf("render=SKIP reason=%v", err)
				} else if strings.TrimSpace(body) == "" {
					renderUnsupported++
					if expectedCoreRender {
						t.Fatal("production renderer returned an empty document")
					}
					t.Log("render=SKIP reason=production path emitted no compatible endpoint")
				} else {
					renderPassed++
					t.Logf("render=PASS format=%s bytes=%d", format, len(body))
				}
			}

			// Core execution is intentionally a separate measure. No core binary
			// is launched from this parity test, so a render PASS is never called
			// a running-core PASS.
			coreRunSkipped++
			t.Log("core-run=SKIP reason=no local synthetic core executable is configured")
		})
	}

	t.Logf("coverage: synthetic=%d; production-131=0 (no anonymized 131 fixture found)", len(profileCoreRenderCases))
	t.Logf("validation: attempted=%d passed=%d failed=%d", len(profileCoreRenderCases), validationPassed, validationFailed)
	t.Logf("render: attempted=%d passed=%d unsupported-or-skipped=%d", renderAttempted, renderPassed, renderUnsupported)
	t.Logf("core-run: attempted=%d skipped=%d", coreRunAttempted, coreRunSkipped)
	if validationPassed != len(profileCoreRenderCases) || validationFailed != 0 {
		t.Fatalf("validation coverage incomplete: passed=%d failed=%d total=%d", validationPassed, validationFailed, len(profileCoreRenderCases))
	}
}

func engineField(engine string) any {
	if engine == "native" {
		return nil
	}
	return engine
}

func cloneProfileConfig(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

func coreRenderFormat(tc struct {
	protocol, engine, subprotocol string
	config                        map[string]any
}) (string, bool) {
	switch {
	case tc.protocol == "xray" && tc.engine == "xray":
		return "xrayjson", true
	case tc.protocol == "xray":
		return "singbox", true
	case tc.protocol == "amneziawg", tc.protocol == "naive", tc.protocol == "mtproto":
		return "", false
	default:
		return "singbox", true
	}
}

func renderSyntheticProfile(tc struct {
	protocol, engine, subprotocol string
	config                        map[string]any
}, format string) (string, error) {
	const token = "synthetic-subscription-token"
	const profileID = "profile-synthetic"
	const squadID = "squad-synthetic"
	now := time.Date(2026, time.December, 15, 0, 0, 0, 0, time.UTC)
	host := snapshot.DirectHost{
		ID:        "host-synthetic",
		ProfileID: profileID,
		BindingID: "binding-synthetic",
		NodeID:    "node-synthetic",
		Link: render.RealityLink{
			Host: "127.0.0.1", Port: 24443, Name: "synthetic", SecurityLayer: "none",
		},
		Full: &snapshot.FullHostOptions{ExtendedFormats: true},
	}
	switch tc.protocol {
	case "xray":
		host.Kind = tc.subprotocol
		if tc.subprotocol == "vmess" || tc.subprotocol == "socks" || tc.subprotocol == "http" {
			host.Kind = "unsupported"
			host.Extra = &render.ClientLinkOptions{Kind: tc.subprotocol}
		}
		network := "raw"
		host.Link.Network = &network
	case "hysteria":
		host.Kind = "unsupported"
		host.Hysteria = &render.HysteriaOptions{ObfsPassword: "synthetic-obfs", UpMbps: "10", DownMbps: "20"}
	case "shadowsocks":
		host.Kind = "unsupported"
		host.Shadowsocks = &render.ShadowsocksOptions{Method: "aes-256-gcm"}
	case "shadowtls":
		host.Kind = "unsupported"
		host.Extra = &render.ClientLinkOptions{Kind: "shadowtls"}
		host.Full.ShadowTLS = &snapshot.ShadowTLSOptions{Handshake: "host.example", Method: "aes-256-gcm", Password: "synthetic-inner"}
	case "tuic":
		host.Kind = "unsupported"
		host.Extra = &render.ClientLinkOptions{Kind: "tuic", ServerName: "host.example", CongestionControl: "bbr"}
	case "anytls":
		host.Kind = "unsupported"
		host.Extra = &render.ClientLinkOptions{Kind: "anytls", ServerName: "host.example"}
	case "naive", "mtproto", "mieru", "amneziawg":
		host.Kind = "unsupported"
		host.Extra = &render.ClientLinkOptions{Kind: tc.protocol, Domain: "host.example", MTU: 1400}
	}

	user := contract.UserRecord{
		ID: "user-synthetic", Username: "synthetic", TokenSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(token))),
		Status: "active", SquadIDs: []string{squadID},
		Credentials: contract.Credentials{
			XrayUUID: "10000000-0000-4000-8000-000000000001", HysteriaPassword: "synthetic-hysteria",
			NaivePassword: "synthetic-naive", AmneziawgPrivateKey: "synthetic-private", AmneziawgPublicKey: "synthetic-public",
		},
	}
	s := snapshot.Snapshot{
		Format: snapshot.FormatVersion, BuiltAt: now,
		Users:       []contract.UserRecord{user},
		Squads:      []contract.SquadRecord{{ID: squadID, HostGrant: &contract.SquadHostGrant{ProfileIDs: []string{profileID}, HostIDs: []string{host.ID}}}},
		DirectHosts: []snapshot.DirectHost{host},
		DirectSettings: &snapshot.DirectSettings{Full: &snapshot.FullSettings{
			ClientFormats: true, RoutingPreset: "proxy-all",
			RequestPolicy: &snapshot.RequestPolicy{
				ExtendedFrames: true, DefaultFormat: "singbox",
				TemplateNames: map[snapshot.TemplateKey]struct{}{},
				Templates:     map[string]map[string]snapshot.RequestTemplate{},
			},
		}},
	}
	m := mirror.New(kernel.FixedClock(now))
	if err := m.Apply("synthetic-profile-core", s, nil); err != nil {
		return "", fmt.Errorf("apply synthetic snapshot: %w", err)
	}
	return m.DirectBody(token, format)
}
