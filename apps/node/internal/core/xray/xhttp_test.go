package xray

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func xhttpWire() xrayInboundCfgWire {
	return xrayInboundCfgWire{
		InboundID:          "dddddddd-4444-4000-8000-000000000004",
		Network:            "xhttp",
		Path:               "/path",
		Host:               "host.example",
		XhttpMode:          "packet-up",
		RealityDest:        "target.example:443",
		RealityServerNames: []string{"sni.example"},
		RealityShortIDs:    []string{"00ff"},
		RealityPrivateKey:  "synthetic-private-key",
		Fingerprint:        "chrome",
	}
}

func applyXHTTP(t *testing.T, a *Adapter, wire xrayInboundCfgWire) error {
	t.Helper()
	raw, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	return a.ApplyInbound(8443, raw)
}

func xhttpFile(t *testing.T, a *Adapter) []byte {
	t.Helper()
	blob, err := os.ReadFile(a.cfg.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	return blob
}

func TestXHTTPFinalServerConfig(t *testing.T) {
	a := sockoptAdapter(t)
	wire := xhttpWire()
	if err := applyXHTTP(t, a, wire); err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{"apply", "restart"} {
		t.Run(stage, func(t *testing.T) {
			if stage == "restart" {
				if err := a.Start(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			var doc struct {
				Inbounds []struct {
					Listen string
					Port   int
					Stream struct {
						Network, Security string
						Sockopt           map[string]int
						XHTTPSettings     struct{ Path, Host, Mode string }
						RealitySettings   struct {
							Dest, PrivateKey      string
							ServerNames, ShortIDs []string
						}
					} `json:"streamSettings"`
				}
			}
			blob := xhttpFile(t, a)
			if err := json.Unmarshal(blob, &doc); err != nil {
				t.Fatal(err)
			}
			if len(doc.Inbounds) != 2 {
				t.Fatal("expected one client inbound and one management inbound")
			}
			in := doc.Inbounds[0]
			stream := in.Stream
			if in.Listen != "127.0.0.1" || in.Port != 8443 || stream.Network != "xhttp" || stream.Security != "reality" {
				t.Fatal("unexpected server socket or transport")
			}
			x, r := stream.XHTTPSettings, stream.RealitySettings
			if x.Path != wire.Path || x.Host != wire.Host || x.Mode != wire.XhttpMode {
				t.Error("XHTTP path, host or mode changed")
			}
			if r.Dest != wire.RealityDest || r.PrivateKey != wire.RealityPrivateKey {
				t.Error("REALITY destination or key changed")
			}
			if len(r.ServerNames) != 1 || r.ServerNames[0] != wire.RealityServerNames[0] {
				t.Error("unexpected REALITY SNI")
			}
			if len(r.ShortIDs) != 1 || r.ShortIDs[0] != wire.RealityShortIDs[0] {
				t.Error("unexpected REALITY short ID")
			}
			if bytes.Contains(blob, []byte(wire.Fingerprint)) {
				t.Error("client fingerprint included in server configuration")
			}
			for field, want := range map[string]int{"tcpUserTimeout": 120000, "tcpKeepAliveIdle": 120, "tcpKeepAliveInterval": 30} {
				if stream.Sockopt[field] != want {
					t.Errorf("invalid XHTTP %s", field)
				}
			}
		})
	}
}

func TestXHTTPRejectsInvalidPublication(t *testing.T) {
	for _, tc := range []struct {
		field  string
		change func(*xrayInboundCfgWire)
	}{
		{"tcpUserTimeout", func(w *xrayInboundCfgWire) { w.TCPUserTimeout = new(15000) }},
		{"tcpKeepAliveIdle", func(w *xrayInboundCfgWire) { w.TCPKeepAliveIdle = new(30) }},
		{"tcpKeepAliveInterval", func(w *xrayInboundCfgWire) { w.TCPKeepAliveInterval = new(-1) }},
	} {
		t.Run(tc.field, func(t *testing.T) {
			a := sockoptAdapter(t)
			wire := xhttpWire()
			wire.TCPUserTimeout, wire.TCPKeepAliveIdle, wire.TCPKeepAliveInterval = new(120000), new(120), new(30)
			if err := applyXHTTP(t, a, wire); err != nil {
				t.Fatal(err)
			}
			before := xhttpFile(t, a)
			previous := storedInbound(t, a)
			check := func(t *testing.T, w xrayInboundCfgWire) {
				t.Helper()
				err := applyXHTTP(t, a, w)
				if err == nil || !strings.Contains(err.Error(), "sockopt."+tc.field) || strings.Contains(err.Error(), wire.RealityPrivateKey) {
					t.Fatalf("expected a redacted refusal for %s", tc.field)
				}
				if !bytes.Equal(before, xhttpFile(t, a)) || !inboundEqual(previous, storedInbound(t, a)) || a.cascade != nil {
					t.Fatal("refused update replaced the running configuration")
				}
			}
			t.Run("mismatch", func(t *testing.T) {
				bad := wire
				tc.change(&bad)
				check(t, bad)
			})
			for _, mutation := range []string{"removed", "wrong type", "zero"} {
				t.Run(mutation, func(t *testing.T) {
					// A raw cascade inbound is appended after all renderer defaults.
					var doc struct{ Inbounds []map[string]any }
					if err := json.Unmarshal(before, &doc); err != nil {
						t.Fatal(err)
					}
					in := doc.Inbounds[0]
					in["tag"], in["port"] = "second", 9443
					options := in["streamSettings"].(map[string]any)["sockopt"].(map[string]any)
					switch mutation {
					case "removed":
						delete(options, tc.field)
					case "wrong type":
						options[tc.field] = wire.RealityPrivateKey
					case "zero":
						options[tc.field] = 0
					}
					raw, err := json.Marshal(in)
					if err != nil {
						t.Fatal(err)
					}
					bad := wire
					bad.Cascade = &CascadeFragments{Inbounds: []json.RawMessage{raw}}
					check(t, bad)
				})
			}
		})
	}
}

func TestXHTTPExplicitZeroAndTransportAliases(t *testing.T) {
	for _, name := range []string{"xhttp", "XHTTP", "splithttp", "SplitHTTP"} {
		t.Run(name, func(t *testing.T) {
			a := sockoptAdapter(t)
			wire := xhttpWire()
			wire.Network = name
			if err := applyXHTTP(t, a, wire); err != nil {
				t.Fatal(err)
			}
			before := xhttpFile(t, a)
			if !bytes.Contains(before, []byte(`"tcpUserTimeout": 120000`)) || !bytes.Contains(before, []byte(`"xhttpSettings"`)) {
				t.Error("missing XHTTP defaults or settings")
			}
			for _, key := range []string{"tcpUserTimeout", "tcpKeepAliveIdle", "tcpKeepAliveInterval"} {
				raw, err := json.Marshal(wire)
				if err != nil {
					t.Fatal(err)
				}
				raw = append(raw[:len(raw)-1], []byte(`,"`+key+`":0}`)...)
				err = a.ApplyInbound(8443, raw)
				if err == nil || !strings.Contains(err.Error(), key) || !bytes.Equal(before, xhttpFile(t, a)) {
					t.Errorf("explicit zero for %s did not preserve the working configuration", key)
				}
			}
		})
	}
}
