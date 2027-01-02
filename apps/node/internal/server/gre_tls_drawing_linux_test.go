package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	wire "github.com/icecompany-tech/iceslab/apps/node/internal/grewire"
)

func TestGRETLSLeafPinRejectsDifferentCertificateWithSameName(t *testing.T) {
	cert, key, err := greProbeTLSIdentity()
	if err != nil {
		t.Fatal(err)
	}
	otherCert, otherKey, err := greProbeTLSIdentity()
	if err != nil {
		t.Fatal(err)
	}
	trust := x509.NewCertPool()
	if !trust.AppendCertsFromPEM([]byte(strings.Join(cert, "\n"))) {
		t.Fatal("could not load the fixture pin")
	}
	for _, tc := range []struct {
		name      string
		cert, key []string
		want      bool
	}{{"pinned leaf", cert, key, true}, {"different leaf", otherCert, otherKey, false}} {
		t.Run(tc.name, func(t *testing.T) {
			pair, err := tls.X509KeyPair([]byte(strings.Join(tc.cert, "\n")), []byte(strings.Join(tc.key, "\n")))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			clientConn, serverConn := net.Pipe()
			defer clientConn.Close()
			defer serverConn.Close()
			server := tls.Server(serverConn, &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12})
			serverDone := make(chan error, 1)
			go func() { serverDone <- server.HandshakeContext(ctx) }()
			client := tls.Client(clientConn, &tls.Config{RootCAs: trust, ServerName: greTLSName, MinVersion: tls.VersionTLS12})
			clientErr := client.HandshakeContext(ctx)
			serverErr := <-serverDone
			if (clientErr == nil) != tc.want || (serverErr == nil) != tc.want {
				t.Fatalf("TLS handshake client=%v server=%v, want success=%t", clientErr, serverErr, tc.want)
			}
		})
	}
}

func TestGREAdditionalTLSProtocolDrawings(t *testing.T) {
	cert, key, err := greProbeTLSIdentity()
	if err != nil {
		t.Fatal(err)
	}
	_, otherKey, err := greProbeTLSIdentity()
	if err != nil {
		t.Fatal(err)
	}
	material := wire.ChainGRETunnel{Iface: "gre-l3", LocalInnerCIDR: "172.23.197.1/32", RemoteInner: "172.23.197.2"}
	for _, protocol := range []string{"vless", "hysteria2", "tuic"} {
		t.Run(protocol, func(t *testing.T) {
			for _, terminal := range []bool{false, true} {
				name := "entry"
				if terminal {
					name = "exit"
				}
				t.Run(name, func(t *testing.T) {
					valid := func(cfg map[string]any, multi bool) bool {
						return checkGREEngineDrawing(greSmokeJSON(t, cfg), material, terminal, multi) == nil
					}
					newDrawing := func() map[string]any { return greProbeDrawing(protocol, terminal, cert, key, material) }
					if !valid(newDrawing(), true) || valid(newDrawing(), false) {
						t.Fatal("GRE admission did not enforce the runtime capability")
					}
					for _, tc := range []struct {
						name string
						edit func(leg, security map[string]any)
					}{
						{"plaintext", func(e, _ map[string]any) { delete(e, "tls") }},
						{"insecure TLS", func(_, tls map[string]any) { tls["insecure"] = true }},
						{"replacement hostname", func(_, tls map[string]any) { tls["server_name"] = "example.invalid" }},
						{"certificate bundle", func(_, tls map[string]any) { tls["certificate"] = append(append([]string{}, cert...), cert...) }},
						{"missing pin", func(_, tls map[string]any) { delete(tls, "certificate") }},
						{"cert path", func(_, tls map[string]any) { tls["certificate_path"] = "/synthetic/ca.pem" }},
						{"reality", func(_, tls map[string]any) { tls["reality"] = map[string]bool{"enabled": true} }},
						{"flow", func(e, _ map[string]any) { e["flow"] = "xtls-rprx-vision" }},
						{"detour", func(e, _ map[string]any) { e["detour"] = "direct" }},
						{"wrong address", func(e, _ map[string]any) {
							if terminal {
								e["listen"] = "0.0.0.0"
							} else {
								e["server"] = "172.23.197.9"
							}
						}},
						{"wrong key or interface", func(e, tls map[string]any) {
							if terminal {
								tls["key"] = otherKey
							} else {
								e["bind_interface"] = "awgl0"
							}
						}},
					} {
						t.Run(tc.name, func(t *testing.T) {
							cfg := newDrawing()
							direction := "outbounds"
							if terminal {
								direction = "inbounds"
							}
							leg := cfg[direction].([]any)[0].(map[string]any)
							tc.edit(leg, leg["tls"].(map[string]any))
							if valid(cfg, true) {
								t.Fatal("unsafe GRE configuration was admitted")
							}
						})
					}
				})
			}
		})
	}
}

func TestGREMultiProtocolStartupRequiresAllSixProfiles(t *testing.T) {
	var calls []string
	run := func(_ context.Context, binary, input string, args ...string) ([]byte, error) {
		if binary != "/synthetic/sing-box" || strings.Join(args, " ") != "check -c /dev/stdin" {
			t.Fatal("unexpected startup invocation")
		}
		var drawing struct {
			In  []greEngineEndpoint `json:"inbounds"`
			Out []greEngineEndpoint `json:"outbounds"`
		}
		if json.Unmarshal([]byte(input), &drawing) != nil || len(drawing.In) != 1 || len(drawing.Out) != 1 {
			t.Fatal("invalid startup drawing")
		}
		calls = append(calls, drawing.In[0].Type+"->"+drawing.Out[0].Type)
		return nil, nil
	}
	if !checkGREMultiProtocol(t.Context(), "/synthetic/sing-box", run) || strings.Join(calls, ",") !=
		"socks->vless,vless->direct,socks->hysteria2,hysteria2->direct,socks->tuic,tuic->direct" {
		t.Fatal("startup did not verify both shapes for each protocol")
	}
	if checkGREMultiProtocol(t.Context(), "/synthetic/sing-box", func(ctx context.Context, binary, input string, args ...string) ([]byte, error) {
		if strings.Contains(input, `"type":"tuic"`) {
			return nil, errors.New("synthetic TUIC build without support")
		}
		return run(ctx, binary, input, args...)
	}) {
		t.Fatal("partial protocol support enabled the health capability")
	}
}

func TestGREMultiProtocolWithPinnedSingBox(t *testing.T) {
	path := os.Getenv("SINGBOX_BIN")
	if path == "" {
		t.Skip("requires the local pinned sing-box binary")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	version, err := greRunStartupCheck(ctx, path, "", "version")
	line, _, _ := strings.Cut(string(version), "\n")
	if err != nil || strings.TrimSpace(line) != greSingBoxVersion {
		t.Fatal("the configured binary is not the supported sing-box version")
	}
	if !checkGREMultiProtocol(ctx, path, greRunStartupCheck) {
		t.Fatal("sing-box rejected at least one GRE entry or exit configuration")
	}
}
