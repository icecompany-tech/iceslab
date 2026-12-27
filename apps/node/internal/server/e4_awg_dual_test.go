//go:build linux

package server

import (
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/amneziawg"
)

// runE4AWGDualMTLS is deliberately opt-in. The panel side supplies two
// independent binding scopes and the 3.1 geometry before setup is signalled;
// the node must then keep both sibling interfaces alive on one adapter.
func runE4AWGDualMTLS(t *testing.T, d personalBridgeDir) {
	t.Helper()
	d.wait(t, "setup", 45*time.Second)
	profile := uuid.MustParse(bridgeUUID(t, string(d.read(t, "profile.id"))))
	binding := uuid.MustParse(bridgeUUID(t, string(d.read(t, "binding.id"))))
	profile3 := uuid.MustParse(bridgeUUID(t, string(d.read(t, "profile3.id"))))
	binding3 := uuid.MustParse(bridgeUUID(t, string(d.read(t, "binding3.id"))))
	geometryRaw := d.read(t, "geometry.json")
	geometry := e4AWG3GeometrySettings(t, geometryRaw)

	configPath := filepath.Join(t.TempDir(), "awg0.conf")
	adapterConfig := e4DeviceConfig(configPath, true)
	opt, err := NewAWGDevicesConfig(profile, binding, adapterConfig, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal("configure dual AWG binding")
	}
	opt, err = opt.WithSecondBinding(profile3, binding3)
	if err != nil {
		t.Fatal("register second AWG binding")
	}
	adapter := opt.Adapter()
	_ = startE4ConfiguredAdapter(t, adapter, configPath)

	serverKey, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal("generate synthetic 1.x AWG key")
	}
	server3Key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal("generate synthetic 3.1 AWG key")
	}
	key := base64.StdEncoding.EncodeToString(serverKey.Bytes())
	key3 := base64.StdEncoding.EncodeToString(server3Key.Bytes())
	wire := map[string]any{
		"inboundId": binding.String(), "serverPrivateKey": key,
		"subnet": "10.66.66.0/24", "obfuscation": json.RawMessage(`{"jc":4,"jmin":40,"jmax":70,"s1":72,"s2":56,"s3":32,"s4":16,"h1":100,"h2":200,"h3":300,"h4":400}`),
	}
	wire3 := map[string]any{
		"inboundId": binding3.String(), "serverPrivateKey": key3,
		"subnet": "10.77.77.0/24", "awgProtocol": 3, "geometry3": json.RawMessage(geometryRaw),
	}
	cfg, err := json.Marshal(wire)
	if err != nil || adapter.ApplyInbound(51820, cfg) != nil {
		t.Fatal("apply synthetic 1.x inbound")
	}
	cfg3, err := json.Marshal(wire3)
	if err != nil || adapter.ApplyInbound(51821, cfg3) != nil {
		t.Fatal("apply synthetic 3.1 inbound")
	}

	fixture := newServerWith(t, adapter)
	config := d.serverTLS(t, fixture)
	base := fixture.cfg
	base.AWGDevices = opt
	s, err := New(base)
	if err != nil {
		t.Fatal("register dual AWG handler on the node router")
	}
	ln, err := net.Listen("unix", filepath.Join(string(d), "agent.sock"))
	if err != nil {
		t.Fatal("listen on private dual AWG socket")
	}
	server := &http.Server{Handler: s.routes(), ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second}
	defer func() {
		if err := server.Close(); err != nil {
			t.Error("close dual AWG fixture server")
		}
	}()
	go func() {
		if err := server.Serve(tls.NewListener(ln, config)); err != http.ErrServerClosed {
			t.Error("dual AWG agent stopped unexpectedly")
		}
	}()
	awgBridgeWrite(t, string(d), "server.pub", base64.StdEncoding.EncodeToString(serverKey.PublicKey().Bytes()))
	awgBridgeWrite(t, string(d), "server3.pub", base64.StdEncoding.EncodeToString(server3Key.PublicKey().Bytes()))
	d.signal(t, "ready")

	steps := []struct {
		name string
		one  []string
		v3   []string
	}{
		{name: "dual-first", one: []string{"10.66.66.2"}},
		{name: "dual-both", one: []string{"10.66.66.2"}, v3: []string{"10.77.77.2"}},
		{name: "dual-preserved", one: []string{"10.66.66.2"}, v3: []string{"10.77.77.2"}},
		{name: "dual-v3", v3: []string{"10.77.77.2"}},
		{name: "empty"},
	}
	for _, step := range steps {
		d.wait(t, step.name, 30*time.Second)
		one, err := os.ReadFile(configPath)
		if err != nil {
			t.Fatal("read 1.x AWG config")
		}
		v3Path := filepath.Join(filepath.Dir(configPath), amneziawg.V3Interface+".conf")
		three, err := os.ReadFile(v3Path)
		if err != nil {
			t.Fatal("read 3.1 AWG config")
		}
		checkE4AWGDualConfig(t, string(one), key, "10.66.66.1/24", 51820, nil, step.name, step.one)
		checkE4AWGDualConfig(t, string(three), key3, "10.77.77.1/24", 51821, geometry, step.name, step.v3)
		for _, ip := range append(append([]string(nil), step.one...), step.v3...) {
			conf := string(one)
			if strings.HasPrefix(ip, "10.77.") {
				conf = string(three)
			}
			public, ok := e4AWGPublicKeyForIP(conf, ip)
			if !ok {
				t.Fatal("missing expected dual AWG peer")
			}
			sum := sha256.Sum256([]byte(public))
			awgBridgeWrite(t, string(d), step.name+"-"+ip, hex.EncodeToString(sum[:]))
		}
		d.signal(t, step.name+".checked")
	}
}

func checkE4AWGDualConfig(t *testing.T, conf, key, address string, port int, geometry map[string]string, step string, wantIPs []string) {
	t.Helper()
	iface, _, _ := strings.Cut(conf, "\n[Peer]")
	iface += "\n"
	if !strings.HasPrefix(iface, "[Interface]\n") || strings.Count(conf, "[Peer]") != len(wantIPs) {
		t.Fatalf("incorrect AWG section or peer count at %s", step)
	}
	for name, want := range map[string]string{"PrivateKey": key, "ListenPort": strconv.Itoa(port), "Address": address} {
		if !strings.Contains(iface, "\n"+name+" = "+want+"\n") {
			t.Fatalf("incorrect AWG setting %s at %s", name, step)
		}
	}
	if geometry == nil {
		for name := range strings.FieldsSeq("MTU RandomTrailers " + e4AWG3ExtendedSettings) {
			if strings.Contains(iface, "\n"+name+" = ") {
				t.Fatalf("unexpected AWG 3.1 setting %s at %s", name, step)
			}
		}
		return
	}
	for name, value := range geometry {
		if value == "" {
			if strings.Contains(iface, "\n"+name+" = ") {
				t.Fatalf("unexpected empty AWG 3.1 setting %s at %s", name, step)
			}
			continue
		}
		if !strings.Contains(iface, "\n"+name+" = "+value+"\n") {
			t.Fatalf("incorrect AWG 3.1 setting %s at %s", name, step)
		}
	}
}

func e4AWGPublicKeyForIP(conf, ip string) (string, bool) {
	for _, part := range strings.Split(conf, "[Peer]")[1:] {
		if !strings.Contains(part, "AllowedIPs = "+ip+"/32\n") {
			continue
		}
		for line := range strings.SplitSeq(part, "\n") {
			if key, ok := strings.CutPrefix(line, "PublicKey = "); ok && key != "" {
				return key, true
			}
		}
	}
	return "", false
}
