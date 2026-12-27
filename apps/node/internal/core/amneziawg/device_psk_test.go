package amneziawg

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

func devicePSKFixture(seed byte) (string, string) {
	raw := bytes.Repeat([]byte{seed}, 32)
	sum := sha256.Sum256(raw)
	return base64.StdEncoding.EncodeToString(raw), hex.EncodeToString(sum[:])
}

func TestDevicePSKValidation(t *testing.T) {
	key, fingerprint := devicePSKFixture(11)
	zero, zeroFingerprint := devicePSKFixture(0)
	for _, tc := range []struct {
		name, key, fingerprint string
		lookupErr              error
		valid                  bool
	}{
		{name: "absent", valid: true},
		{name: "matching", key: key, fingerprint: fingerprint, valid: true},
		{name: "provider secret without fingerprint", key: key},
		{name: "fingerprint without key", fingerprint: fingerprint},
		{name: "mismatch", key: key, fingerprint: zeroFingerprint},
		{name: "uppercase fingerprint", key: key, fingerprint: strings.ToUpper(fingerprint)},
		{name: "zero key", key: zero, fingerprint: zeroFingerprint},
		{name: "base64 without padding", key: strings.TrimSuffix(key, "="), fingerprint: fingerprint},
		{name: "overlong decoded key", key: strings.Repeat("A", 44), fingerprint: fingerprint},
		{name: "newline in key", key: key[:10] + "\n" + key[10:], fingerprint: fingerprint},
		{name: "lookup error", key: key, fingerprint: fingerprint, lookupErr: errors.New(key)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &Adapter{cfg: Config{Inbound: validInbound(), DevicePSK: func(pub string) (string, error) {
				if pub != testWGPubKeyA {
					t.Fatal("lookup was not scoped to the device public key")
				}
				return tc.key, tc.lookupErr
			}}}
			got, err := a.resolveDevicePSK(Peer{PublicKey: testWGPubKeyA, PSKSHA256: tc.fingerprint})
			if tc.valid {
				if err != nil || got != tc.key {
					t.Fatal("valid local PSK did not match")
				}
			} else if got != "" || err != ErrDevicePSK {
				t.Fatal("invalid PSK was accepted or its provider error escaped")
			}
		})
	}
}

func TestDevicePSKRenderRestoreAndRevoke(t *testing.T) {
	for _, gen := range []struct {
		name, iface, network string
		version              int
	}{{"1.x", "awg0", "10.66.66.", 1}, {"3.1", V3Interface, "10.67.67.", 3}} {
		t.Run(gen.name, func(t *testing.T) {
			const binding = "binding-with-device-psk"
			keyA, hashA := devicePSKFixture(12)
			keyB, hashB := devicePSKFixture(13)
			keys := map[string]string{testWGPubKeyA: keyA, testWGPubKeyB: keyB}
			var journal bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&journal, nil))
			dir := t.TempDir()
			cfg := Config{MultiDevice: true, Inbound: InboundConfig{Interface: "awg0"}, ConfigPath: filepath.Join(dir, "awg0.conf"),
				DevicePSK: func(pub string) (string, error) {
					if pub == testWGPubKeyC {
						t.Fatal("legacy peer consulted the device PSK provider")
					}
					return keys[pub], nil
				}}
			a := New(cfg, logger)
			if err := a.ApplyInbound(51820, inboundJSON(t, binding, gen.version, fixtureWire(t))); err != nil {
				t.Fatal("could not configure the synthetic binding")
			}
			legacy := core.User{UserID: "neighbor", AmneziaWGPublicKey: testWGPubKeyC}
			if gen.version == 1 {
				legacy.AmneziaWGAllowedIP = gen.network + "44"
			} else {
				legacy.AmneziaWGAllowedIP3 = gen.network + "44"
			}
			if err := a.AddUser(legacy); err != nil {
				t.Fatal("could not configure the legacy neighbor")
			}
			set := UserDeviceSet{UserID: "alice", Version: 1, Devices: []UserDevice{
				{DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: gen.network + "42", PSKSHA256: hashA},
				{DeviceID: "laptop", PublicKey: testWGPubKeyB, AllowedIP: gen.network + "43", PSKSHA256: hashB},
			}}
			confPath := filepath.Join(dir, gen.iface+".conf")
			statePath := peerStatePath(confPath)
			read := func(path string) string {
				t.Helper()
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal("could not read synthetic AWG file")
				}
				return string(b)
			}
			assertNoSecret := func() {
				t.Helper()
				for _, key := range []string{keyA, keyB} {
					if strings.Contains(read(statePath), key) || strings.Contains(journal.String(), key) {
						t.Fatal("raw PSK reached saved state or journal")
					}
				}
			}
			if err := a.ApplyBindingDeviceSnapshot(binding, set); err != nil {
				t.Fatal("could not configure both protected devices")
			}
			before := read(confPath)
			if !strings.Contains(before, "PublicKey = "+testWGPubKeyA+"\nPresharedKey = "+keyA+"\n") ||
				!strings.Contains(before, "PublicKey = "+testWGPubKeyB+"\nPresharedKey = "+keyB+"\n") ||
				!strings.Contains(before, "PublicKey = "+testWGPubKeyC+"\nAllowedIPs = ") ||
				!strings.Contains(read(statePath), hashA) || !strings.Contains(read(statePath), hashB) {
				t.Fatal("PSK projection or saved fingerprints did not match the roster")
			}
			assertNoSecret()
			a = New(cfg, logger)
			if err := a.Start(t.Context()); err != nil || read(confPath) != before {
				t.Fatal("restart did not restore the exact protected configuration")
			}
			if err := a.ApplyBindingDeviceSnapshot(binding, set); err != nil {
				t.Fatal("valid exact replay was refused")
			}
			changed := cloneUserDeviceSet(set)
			changed.Devices[0].PSKSHA256 = hashB
			if err := a.ApplyBindingDeviceSnapshot(binding, changed); err != ErrMultiDeviceVersion {
				t.Fatal("the same revision accepted different PSK metadata")
			}
			delete(keys, testWGPubKeyA)
			if err := a.ApplyBindingDeviceSnapshot(binding, set); err != ErrDevicePSK {
				t.Fatal("exact replay accepted an unavailable PSK")
			}
			down := cloneUserDeviceSet(set)
			down.Version++
			down.Devices[0].PSKSHA256 = ""
			if err := a.ApplyBindingDeviceSnapshot(binding, down); err != ErrDevicePSK {
				t.Fatal("a newer revision downgraded the existing protected device")
			}
			a = New(cfg, logger)
			if err := a.Start(t.Context()); !errors.Is(err, ErrDevicePSK) || read(confPath) != before {
				t.Fatal("startup silently removed protection or changed the saved configuration")
			}
			if err := a.ApplyBindingDeviceSnapshot(binding, UserDeviceSet{UserID: set.UserID, Version: 2, Devices: set.Devices[1:]}); err != nil {
				t.Fatal("could not revoke the device whose key was already removed")
			}
			partial := read(confPath)
			if strings.Contains(partial, keyA) || !strings.Contains(partial, "PresharedKey = "+keyB+"\n") || !strings.Contains(partial, testWGPubKeyC) {
				t.Fatal("partial withdrawal changed the surviving peer configuration")
			}
			delete(keys, testWGPubKeyB)
			if err := a.ApplyBindingDeviceSnapshot(binding, UserDeviceSet{UserID: set.UserID, Version: 3}); err != nil {
				t.Fatal("empty withdrawal required a deleted PSK")
			}
			if final := read(confPath); strings.Contains(final, "PresharedKey = ") || !strings.Contains(final, testWGPubKeyC) {
				t.Fatal("full withdrawal did not preserve the legacy neighbor")
			}
			assertNoSecret()
		})
	}
}

func TestDevicePSKRestoreResyncsAndRetirementNeedsNoProvider(t *testing.T) {
	removedKey, removedFingerprint := devicePSKFixture(14)
	key, fingerprint := devicePSKFixture(15)
	keys := map[string]string{testWGPubKeyA: removedKey, testWGPubKeyB: key}
	logger := slog.New(slog.DiscardHandler)
	inbound := validInbound()
	inbound.Interface = "awg0"
	cfg := Config{MultiDevice: true, Inbound: inbound, ConfigPath: filepath.Join(t.TempDir(), "awg0.conf"),
		DevicePSK: func(pub string) (string, error) { return keys[pub], nil }}
	a := New(cfg, logger)
	set := UserDeviceSet{UserID: "alice", Version: 1, Devices: []UserDevice{
		{DeviceID: "phone", PublicKey: testWGPubKeyA, AllowedIP: "10.66.66.42", PSKSHA256: removedFingerprint},
		{DeviceID: "laptop", PublicKey: testWGPubKeyB, AllowedIP: "10.66.66.43", PSKSHA256: fingerprint},
	}}
	if err := a.SyncUserDevices(set); err != nil {
		t.Fatal("configure synthetic PSK device")
	}
	delete(keys, testWGPubKeyA)
	if err := a.RevokeUserDevice(set.UserID, set.Devices[0].DeviceID, 2); err != nil {
		t.Fatal("single-device withdrawal did not preserve the other PSK")
	}
	var syncs int
	cfg.AwgQuickBin, cfg.AwgBin = "synthetic-quick", "synthetic-awg"
	cfg.runCmd = func(_ context.Context, name string, args ...string) ([]byte, error) {
		switch name + " " + args[0] {
		case "synthetic-quick up":
			return []byte("already exists"), errors.New("synthetic interface already up")
		case "synthetic-quick strip":
			return os.ReadFile(cfg.ConfigPath)
		case "synthetic-awg syncconf":
			syncs++
			data, err := os.ReadFile(args[2])
			if err != nil || !bytes.Contains(data, []byte("PresharedKey = "+key+"\n")) || bytes.Contains(data, []byte(removedKey)) {
				t.Fatal("startup sync restored the wrong protected peers")
			}
			return nil, nil
		case "iptables -t":
			return nil, errors.New("synthetic legacy rule absent")
		default:
			t.Fatal("unexpected AWG command")
			return nil, nil
		}
	}
	previous := interfaceExists
	interfaceExists = func(string) bool { return true }
	t.Cleanup(func() { interfaceExists = previous })
	a = New(cfg, logger)
	if err := a.Start(t.Context()); err != nil || syncs != 1 {
		t.Fatal("startup did not synchronize the already-up synthetic interface")
	}
	cfg.AwgQuickBin, cfg.AwgBin, cfg.DevicePSK = "", "", nil
	previousAbsent := peerInterfaceAbsent
	peerInterfaceAbsent = func(string) bool { return true }
	t.Cleanup(func() { peerInterfaceAbsent = previousAbsent })
	a = New(cfg, logger)
	if err := a.Idle(t.Context()); err != nil {
		t.Fatal("could not retire the binding after the provider removed its key")
	}
	if _, err := os.Stat(cfg.ConfigPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("retirement left the PSK configuration on disk")
	}
}
