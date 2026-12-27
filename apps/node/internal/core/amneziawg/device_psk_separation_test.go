package amneziawg

import (
	"bytes"
	"crypto/ecdh"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDevicePSKRejectsKeyReuse(t *testing.T) {
	serverSecret, err := ecdh.X25519().NewPrivateKey(bytes.Repeat([]byte{27}, 32))
	if err != nil {
		t.Fatal("create synthetic interface key")
	}
	serverPrivate := base64.StdEncoding.EncodeToString(serverSecret.Bytes())
	for _, iface := range []string{"awg0", V3Interface} {
		t.Run(iface, func(t *testing.T) {
			inbound := validInbound()
			inbound.Interface, inbound.PrivateKey = iface, serverPrivate
			if iface == V3Interface {
				geometry, err := fixtureWire(t).toGeometry()
				if err != nil {
					t.Fatal("parse synthetic AWG 3.1 geometry")
				}
				inbound.Geometry = &geometry
			}
			for _, tc := range []struct{ name, key string }{
				{"server private key", serverPrivate},
				{"server public key", base64.StdEncoding.EncodeToString(serverSecret.PublicKey().Bytes())},
				{"device public key", testWGPubKeyA},
			} {
				t.Run(tc.name, func(t *testing.T) {
					const binding = "synthetic-psk-binding"
					raw, err := base64.StdEncoding.DecodeString(tc.key)
					if err != nil {
						t.Fatal("decode the synthetic key")
					}
					digest := sha256.Sum256(raw)
					set := UserDeviceSet{UserID: "alice", Version: 1, Devices: []UserDevice{{
						DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42", PSKSHA256: hex.EncodeToString(digest[:]),
					}}}
					var journal bytes.Buffer
					logger := slog.New(slog.NewTextHandler(&journal, nil))
					cfg := Config{Inbound: inbound, ConfigPath: filepath.Join(t.TempDir(), iface+".conf"), MultiDevice: true,
						DevicePSK: func(string) (string, error) { return tc.key, nil }}
					a := New(cfg, logger)
					a.inboundID = binding
					if err := a.ApplyBindingDeviceSnapshot(binding, set); err != ErrDevicePSK || a.multiVersions[set.UserID] != 0 {
						t.Fatal("a colliding PSK reached the initial grant or its revision")
					}
					// Simulate a confirmed record written by the previous version.
					device := set.Devices[0]
					a.multiVersions[set.UserID] = set.Version
					a.multiPeers[set.UserID] = map[string]Peer{device.DeviceID: {
						PublicKey: device.PublicKey, AllowedIP: device.AllowedIP + "/32", PSKSHA256: device.PSKSHA256, device: true,
					}}
					if err := a.ApplyBindingDeviceSnapshot(binding, set); err != ErrDevicePSK {
						t.Fatal("an exact replay acknowledged a colliding PSK")
					}
					state, err := json.Marshal(a.stateLocked())
					if err != nil || os.WriteFile(a.statePath(), state, 0o600) != nil {
						t.Fatal("write synthetic previous-version state")
					}
					restored := New(cfg, logger)
					if err := restored.Start(t.Context()); !errors.Is(err, ErrDevicePSK) || strings.Contains(err.Error(), tc.key) {
						t.Fatal("restore accepted or disclosed a colliding PSK")
					}
					if _, err := os.Stat(cfg.ConfigPath); !errors.Is(err, os.ErrNotExist) || strings.Contains(journal.String(), tc.key) {
						t.Fatal("a colliding PSK reached the configuration or journal")
					}
				})
			}
			key, fingerprint := devicePSKFixture(29)
			a := &Adapter{cfg: Config{Inbound: inbound, DevicePSK: func(string) (string, error) { return key, nil }}}
			peer := Peer{PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42/32", PSKSHA256: fingerprint, device: true}
			if got, err := a.renderConfig(inbound, []Peer{peer}); err != nil || !strings.Contains(got, "PresharedKey = "+key+"\n") {
				t.Fatal("an independent PSK was not rendered")
			}
			inbound.PrivateKey = key
			if got, err := a.renderConfig(inbound, []Peer{peer}); !errors.Is(err, ErrDevicePSK) || got != "" {
				t.Fatal("the renderer compared the PSK against the old interface key")
			}
		})
	}
}
