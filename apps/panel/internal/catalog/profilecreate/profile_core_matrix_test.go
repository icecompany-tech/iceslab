package profilecreate

import (
	"encoding/json"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profileinput"
)

// This is the executable, anonymized protocol→engine matrix used by QA. It
// deliberately exercises the production profile parser, config normalizer and
// operator-history preparation path instead of checking a copied list of names.
func TestSyntheticProfileCoreMatrixUsesRealValidatorsAndPreparation(t *testing.T) {
	cases := []struct {
		protocol, engine, subprotocol string
		config                        map[string]any
	}{
		{"xray", "xray", "vless", map[string]any{}},
		{"xray", "xray", "trojan", map[string]any{}},
		{"xray", "xray", "vmess", map[string]any{}},
		{"xray", "xray", "socks", map[string]any{"security": "none", "network": "raw"}},
		{"xray", "xray", "http", map[string]any{"security": "none", "network": "raw"}},
		{"xray", "singbox", "vless", map[string]any{}},
		{"xray", "singbox", "trojan", map[string]any{}},
		{"hysteria", "hysteria", "", map[string]any{}},
		{"hysteria", "singbox", "", map[string]any{}},
		{"amneziawg", "native", "", map[string]any{"subnet": "10.66.0.0/24", "serverPrivateKey": "synthetic", "serverPublicKey": "synthetic", "obfuscation": map[string]any{}}},
		{"shadowsocks", "xray", "", map[string]any{}},
		{"shadowsocks", "singbox", "", map[string]any{}},
		{"shadowtls", "singbox", "", map[string]any{}},
		{"tuic", "singbox", "", map[string]any{}},
		{"anytls", "singbox", "", map[string]any{}},
		{"naive", "native", "", map[string]any{"hostname": "host.example", "tlsEmail": "user@example.org"}},
		{"mtproto", "native", "", map[string]any{}},
		{"mieru", "native", "", map[string]any{"mtu": 1400}},
	}
	for _, tc := range cases {
		t.Run(tc.protocol+"/"+tc.engine+"/"+tc.subprotocol, func(t *testing.T) {
			cfg := mapsClone(tc.config)
			if tc.subprotocol != "" {
				cfg["subprotocol"] = tc.subprotocol
			}
			bodyMap := map[string]any{"name": "synthetic", "protocol": tc.protocol, "config": cfg}
			if tc.engine != "native" {
				bodyMap["engine"] = tc.engine
			}
			body, err := json.Marshal(bodyMap)
			if err != nil {
				t.Fatal(err)
			}
			in, err := profileinput.Parse(body)
			if err != nil {
				t.Fatal("production profile parser rejected allowed pair", err)
			}
			rawConfig, err := json.Marshal(in.Config)
			if err != nil {
				t.Fatal(err)
			}
			normalized, err := prepare(tc.protocol, rawConfig)
			if err != nil {
				t.Fatal("production config normalizer rejected allowed pair", err)
			}
			if normalized == nil {
				t.Fatal("normalizer returned nil config")
			}
			_ = operatorConfig(tc.protocol, normalized)
		})
	}
}

func mapsClone(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}
