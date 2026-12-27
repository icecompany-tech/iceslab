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
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core/amneziawg"
)

// TestE4AWGDeviceMTLS pairs with TestE4AWGDeliveryPostgres. The bridge carries
// ephemeral TLS material, identities and test assertions. All changes to the
// adapter's device set must arrive via the pinned HTTPS handler.
func TestE4AWGDeviceMTLS(t *testing.T) {
	path := os.Getenv("ICESLAB_E4_AWG_BRIDGE_DIR")
	if path == "" {
		t.Skip("requires isolated AWG delivery runner")
	}
	info, err := os.Lstat(path)
	if err != nil || !filepath.IsAbs(path) || info.Mode() != os.ModeDir|0700 {
		t.Fatal("expected a private AWG bridge directory")
	}
	real, err := filepath.EvalSymlinks(path)
	st, ok := info.Sys().(*syscall.Stat_t)
	if err != nil || real != path || !ok || int(st.Uid) != os.Geteuid() {
		t.Fatal("unexpected AWG bridge owner or path")
	}
	iface := "awg0"
	switch os.Getenv("ICESLAB_E4_AWG_GENERATION") {
	case "", "1":
	case "3":
		iface = amneziawg.V3Interface
	case "dual":
		runE4AWGDualMTLS(t, personalBridgeDir(path))
		return
	default:
		t.Fatal("ICESLAB_E4_AWG_GENERATION must be 1, 3, or dual")
	}
	d := personalBridgeDir(path)
	d.wait(t, "setup", 45*time.Second)
	profile := uuid.MustParse(bridgeUUID(t, string(d.read(t, "profile.id"))))
	binding := uuid.MustParse(bridgeUUID(t, string(d.read(t, "binding.id"))))
	configPath := filepath.Join(t.TempDir(), iface+".conf")
	adapterConfig := e4DeviceConfig(configPath, true)
	store, err := OpenAWGDeviceKeyDirectory(path)
	if err != nil {
		t.Fatal("open private AWG key store")
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Error("key directory close failed")
		}
	}()
	adapterConfig.DevicePSK = store.Lookup
	if iface == amneziawg.V3Interface {
		adapterConfig.Inbound = amneziawg.InboundConfig{Interface: iface}
	}
	opt, err := NewAWGDevicesConfig(profile, binding, adapterConfig, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal("configure opt-in AWG binding")
	}
	adapter := opt.Adapter()
	read := startE4ConfiguredAdapter(t, adapter, configPath)
	serverKey, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal("generate temporary AWG key")
	}
	key := base64.StdEncoding.EncodeToString(serverKey.Bytes())
	wire := map[string]any{"inboundId": binding.String(), "serverPrivateKey": key, "subnet": "10.66.66.0/24"}
	var geometry map[string]string
	if iface == amneziawg.V3Interface {
		raw := d.read(t, "geometry.json")
		geometry = e4AWG3GeometrySettings(t, raw)
		wire["awgProtocol"], wire["geometry3"] = 3, json.RawMessage(raw)
	} else {
		wire["obfuscation"] = json.RawMessage(`{"jc":4,"jmin":40,"jmax":70,"s1":72,"s2":56,"s3":32,"s4":16,"h1":100,"h2":200,"h3":300,"h4":400}`)
	}
	cfg, err := json.Marshal(wire)
	if err != nil || adapter.ApplyInbound(51820, cfg) != nil {
		t.Fatal("apply synthetic AWG inbound")
	}
	checkE4AWGInterface(t, read(), key, geometry, "setup", 0)
	// Load the synthetic panel pin before New freezes its opt-in scope.
	fixture := newServerWith(t, adapter)
	config := d.serverTLS(t, fixture)
	base := fixture.cfg
	base.AWGDevices = opt
	s, err := New(base)
	if err != nil {
		t.Fatal("register scoped AWG handler on the node router")
	}
	ln, err := net.Listen("unix", filepath.Join(path, "agent.sock"))
	if err != nil {
		t.Fatal("listen on private agent socket")
	}
	// Before service-pair, report the real config-only adapter. The panel
	// verifies it cannot satisfy the generation-3 gate. For the scheduler's
	// two-device preservation scenario only, supply the module facts of the
	// synthetic installed core. All device commands still use s.routes().
	handler := s.routes()
	var scheduled atomic.Bool
	if iface == amneziawg.V3Interface {
		health := newServerWith(t, &e4InstalledAWG3{adapter}).routes()
		routes := handler
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/healthz" && scheduled.Load() {
				health.ServeHTTP(w, r)
				return
			}
			routes.ServeHTTP(w, r)
		})
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second}
	defer func() {
		if err := server.Close(); err != nil {
			t.Error("close AWG fixture server")
		}
	}()
	go func() {
		if err := server.Serve(tls.NewListener(ln, config)); err != http.ErrServerClosed {
			t.Error("private AWG agent stopped unexpectedly")
		}
	}()
	awgBridgeWrite(t, path, "server.pub", base64.StdEncoding.EncodeToString(serverKey.PublicKey().Bytes()))
	d.signal(t, "ready")
	for _, step := range []struct {
		name string
		ips  []string
	}{
		{"mismatch", nil},
		{"first", []string{"10.66.66.2"}},
		{"timeout", nil},
		{"denied", nil},
		{"a-reissue", []string{"10.66.66.2"}},
		{"both", []string{"10.66.66.2", "10.66.66.3"}},
		{"preserved", []string{"10.66.66.3"}},
		{"second", []string{"10.66.66.3"}},
		{"bd", []string{"10.66.66.3", "10.66.66.5"}},
		{"owner-revoked", []string{"10.66.66.3"}},
		{"pending-be", []string{"10.66.66.3", "10.66.66.6"}},
		{"pending-removed", []string{"10.66.66.3"}},
		{"bc", []string{"10.66.66.3", "10.66.66.4"}},
		{"all-withdrawn", nil},
		{"one-reissued", []string{"10.66.66.3"}},
		{"background", nil},
		{"restored", []string{"10.66.66.3"}},
		{"empty", nil},
		{"relink-empty", nil},
		{"linked-active", []string{"10.66.66.8"}},
		{"unlinked-empty", nil},
		{"service-active", []string{"10.66.66.9"}},
		{"service-pair", []string{"10.66.66.9", "10.66.66.10"}},
		{"service-preserved", []string{"10.66.66.10"}},
		{"service-empty", nil},
	} {
		wait := 30 * time.Second
		switch step.name {
		case "service-pair":
			wait = 45 * time.Second
		case "service-preserved", "service-empty":
			wait = 55 * time.Second
		}
		d.wait(t, step.name, wait)
		conf := read()
		count := 0
		if step.name == "bd" {
			count = 1
		}
		if strings.Count(conf, "PresharedKey = ") != count {
			t.Fatal("wrong number of keyed peers")
		}
		checkE4AWGInterface(t, conf, key, geometry, step.name, len(step.ips))
		for _, ip := range step.ips {
			found := false
			for _, part := range strings.Split(conf, "[Peer]")[1:] {
				if !strings.Contains(part, "AllowedIPs = "+ip+"/32\n") {
					continue
				}
				for line := range strings.SplitSeq(part, "\n") {
					if public, ok := strings.CutPrefix(line, "PublicKey = "); ok {
						if ip == "10.66.66.5" {
							psk, err := adapterConfig.DevicePSK(public)
							if err != nil || psk == "" || !strings.Contains(part, "\nPresharedKey = "+psk+"\n") {
								t.Fatal("device PSK not installed for the correct peer")
							}
							saved, err := os.ReadFile(strings.TrimSuffix(configPath, ".conf") + ".state.json")
							if err != nil || strings.Contains(string(saved), psk) {
								t.Fatal("unsafe device state")
							}
						}
						sum := sha256.Sum256([]byte(public))
						awgBridgeWrite(t, path, step.name+"-"+ip, hex.EncodeToString(sum[:]))
						found = true
					}
				}
			}
			if !found {
				t.Fatalf("missing peer in %s", step.name)
			}
		}
		if step.name == "service-pair" {
			scheduled.Store(true)
		}
		d.signal(t, step.name+".checked")
	}
}

func awgBridgeWrite(t *testing.T, dir, name, value string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal("create AWG check output")
	}
	_, err = f.WriteString(value)
	if closeErr := f.Close(); err != nil || closeErr != nil {
		t.Fatal("write AWG check output")
	}
}

// Only the module and tools report is synthetic. Config-only mode cannot
// prove installation of a kernel module on the disposable test machine.
type e4InstalledAWG3 struct{ *amneziawg.Adapter }

func (*e4InstalledAWG3) Installed() bool       { return true }
func (*e4InstalledAWG3) CoreVersion() string   { return "3.1.20260906" }
func (*e4InstalledAWG3) ToolsVersion() string  { return "3.1.20260812" }
func (*e4InstalledAWG3) AwgProtocol() int      { return 3 }
func (*e4InstalledAWG3) AwgGenerations() []int { return []int{1, 3} }
