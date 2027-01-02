//go:build linux

package server

import (
	"context"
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
	"runtime"
	"strconv"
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
	generation := os.Getenv("ICESLAB_E4_AWG_GENERATION")
	switch generation {
	case "", "1":
	case "3":
		iface = amneziawg.V3Interface
	case "dual", "dual-lease":
		runE4AWGDualMTLS(t, personalBridgeDir(path))
		return
	case "lease":
		if os.Getenv("ICESLAB_E4_AWG3_TUNNEL") == "1" {
			if os.Getenv("ICESLAB_E4_AWG_TUNNEL") != "1" {
				t.Fatal("AWG 3.1 lease requires the tunnel pair")
			}
			iface = amneziawg.V3Interface
		}
		if os.Getenv("ICESLAB_AWG_FENCE_LAB") != "1" || os.Getenv("ICESLAB_AWG_FENCE_DRIVER") != "1" {
			t.Fatal("AWG lease mode requires the isolated fence runner")
		}
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		checkAWGFenceDriverNamespace(t)
	default:
		t.Fatal("ICESLAB_E4_AWG_GENERATION must be 1, 3, dual, dual-lease, or lease")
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
	ab := os.Getenv("ICESLAB_E4_AWG_AB") == "1"
	if generation == "lease" && !ab {
		adapterConfig.Inbound.Address = "10.77.0.1/24"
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
	if generation == "lease" && !ab {
		wire["subnet"] = "10.77.0.0/24"
	}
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
	var leaseFence e4ObservedLeaseFence
	abGate := &dualLeaseFence{iface: "awg0"}
	var liveAB amneziawg.DeviceFence
	if ab {
		if generation != "lease" {
			t.Fatal("A/B needs device leases")
		}
		checkE4AWGDualConfig(t, read(), key, "10.66.66.1/24", 51820, nil, "setup", nil)
		liveAB = realDualFence(t, abGate)
		opt, err = opt.WithDeviceLeases(t.Context(), liveAB)
		if err != nil {
			t.Fatal("enroll A/B device fence")
		}
	} else if generation == "lease" {
		checkE4AWGLeasePeers(t, read(), key, d, "setup", nil)
		gate, err := amneziawg.NewNFTDeviceFence(t.Context(), iface, os.Getenv("ICESLAB_AWG_FENCE_NFT_SHA256"))
		if err != nil {
			t.Fatal("open isolated AWG device fence")
		}
		defer func() {
			if err := gate.Close(); err != nil {
				t.Error("close isolated AWG device fence")
			}
		}()
		leaseFence.DeviceFence = gate
		opt, err = opt.WithDeviceLeases(t.Context(), &leaseFence)
		if err != nil {
			t.Fatal("enroll isolated AWG device fence")
		}
	} else {
		checkE4AWGInterface(t, read(), key, geometry, "setup", 0)
	}
	// Load the synthetic panel pin before New freezes its opt-in scope.
	fixture := newServerWith(t, adapter)
	config := d.serverTLS(t, fixture)
	if generation != "lease" && os.Getenv("ICESLAB_E4_PORT_BRIDGE") == "" {
		defer startPortExit(t, d, fixture.cfg, config)()
	}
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
	var entry abEntryHTTP
	if ab {
		handler = entry.handler(handler)
	}
	var scheduled atomic.Bool
	var leaseRequests e4AWGLeaseRequests
	if generation == "lease" {
		if os.Getenv("ICESLAB_E4_AWG_TUNNEL") == "1" {
			handler = liveTunnelReceipt(handler, configPath, filepath.Join(filepath.Dir(path), "tunnel.sock"))
		}
		handler = leaseRequests.observe(handler)
	}
	if iface == amneziawg.V3Interface {
		health := newServerWith(t, &e4InstalledAWG3{adapter}).routes()
		routes := handler
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/healthz" && (scheduled.Load() || generation == "lease") {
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
	if ab {
		checkABDeviceDelivery(t, d, read, key, &leaseRequests, abGate, liveAB, base, &entry)
		return
	}
	if generation == "lease" {
		type leaseStep struct {
			name    string
			ips     []string
			applied uint64
		}
		steps := []leaseStep{
			{"lease-active", []string{"10.77.0.11", "10.77.0.12"}, 2},
			{"lease-renewed", []string{"10.77.0.11", "10.77.0.12"}, 3},
			{"lease-reduced", []string{"10.77.0.12"}, 4},
		}
		endpoint := os.Getenv("ICESLAB_E4_AWG_ENDPOINT") == "1"
		finalCount := uint64(5)
		if endpoint {
			if os.Getenv("ICESLAB_E4_AWG_TUNNEL") != "1" || os.Getenv("ICESLAB_E4_AWG_OUTAGE") == "1" {
				t.Fatal("invalid endpoint test mode")
			}
			steps = []leaseStep{steps[0], {"lease-endpoint", steps[0].ips, 3}, {"lease-reimport", steps[0].ips, 4}, {"lease-reduced", steps[2].ips, 5}}
			finalCount = 6
		}
		if os.Getenv("ICESLAB_E4_AWG_OUTAGE") == "1" {
			for _, name := range []string{"lease-isolated", "lease-last-live", "lease-expired", "lease-replayed"} {
				steps = append(steps, leaseStep{name, []string{"10.77.0.12"}, 4})
			}
		}
		steps = append(steps, leaseStep{"lease-withdrawn", nil, finalCount})
		var survivor string
		for _, step := range steps {
			budget := 65 * time.Second
			if step.name == "lease-last-live" {
				budget = 130 * time.Second
			}
			d.wait(t, step.name, budget)
			leaseRequests.check(t, step.name, step.applied)
			conf := read()
			checkE4AWGLeasePeers(t, conf, key, d, step.name, step.ips)
			if step.name == "lease-reduced" {
				survivor = conf
			}
			if step.applied == finalCount-1 && conf != survivor {
				t.Fatal("surviving config changed before cleanup")
			}
			cutoff := leaseFence.cutoff.Load()
			if step.name == "lease-renewed" || step.name == "lease-reimport" {
				if cutoff <= time.Now().Unix() {
					t.Fatal("missing renewed device deadline")
				}
				leaseFence.preserve.Store(cutoff)
			}
			if step.name == "lease-reduced" {
				if leaseFence.preserve.Swap(0) != cutoff || leaseFence.gap.Load() {
					t.Fatal("surviving device lost its original deadline during reduction")
				}
			}
			awgBridgeWrite(t, path, step.name+".until", strconv.FormatInt(cutoff, 10))
			d.signal(t, step.name+".checked")
		}
		d.wait(t, "lease-finish", 65*time.Second)
		leaseRequests.check(t, "lease-finish", finalCount)
		return
	}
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
		if step.name == "both" && os.Getenv("ICESLAB_E4_PORT_ROUTER") == "1" {
			if generation != "1" || os.Getenv("ICESLAB_E4_PORT_BRIDGE") == "" {
				t.Fatal("unexpected router fixture")
			}
			awgBridgeWrite(t, path, "router.node", conf)
		}
		if step.name == "service-pair" {
			scheduled.Store(true)
		}
		d.signal(t, step.name+".checked")
		if step.name == "both" && os.Getenv("ICESLAB_E4_PORT_SCHEDULED") == "1" {
			// Port installation and cleanup must leave both device profiles intact.
			for _, stage := range []string{"ports-ready", "ports-drained"} {
				d.wait(t, stage, 30*time.Second)
				if read() != conf {
					t.Fatalf("AWG profiles changed at %s", stage)
				}
				d.signal(t, stage+".checked")
			}
		}
	}
}

// Observe all successful kernel readbacks, including any transient
// empty set between narrowing the roster and acknowledging it.
type e4ObservedLeaseFence struct {
	amneziawg.DeviceFence
	preserve, cutoff atomic.Int64
	gap              atomic.Bool
}

func (f *e4ObservedLeaseFence) Check(ctx context.Context, name string, leases []amneziawg.DeviceFenceLease) error {
	if err := f.DeviceFence.Check(ctx, name, leases); err != nil {
		return err
	}
	var cutoff int64
	for _, peer := range leases {
		if peer.IP.String() == "10.77.0.12" {
			cutoff = peer.Until.Unix()
		}
	}
	if expected := f.preserve.Load(); expected != 0 && expected != cutoff {
		f.gap.Store(true)
	}
	f.cutoff.Store(cutoff)
	return nil
}

type e4AWGLeaseRequests struct {
	v2, applied, probes, ready, attempts atomic.Uint64
}

func (c *e4AWGLeaseRequests) observe(routes http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case awgDeviceLeaseCheckPath:
			c.probes.Add(1)
			w = &e4AWGLeaseResponse{ResponseWriter: w, applied: &c.ready}
		case awgDevicesReconcilePath:
			c.v2.Add(1)
		case awgDeviceLeasePath:
			c.attempts.Add(1)
			w = &e4AWGLeaseResponse{ResponseWriter: w, applied: &c.applied}
		}
		routes.ServeHTTP(w, r)
	})
}

func (c *e4AWGLeaseRequests) check(t *testing.T, step string, applied uint64) {
	t.Helper()
	expected := applied
	if os.Getenv("ICESLAB_E4_AWG_AB") == "1" && applied >= 3 {
		expected++
	} // rejected replay of the first grant
	if os.Getenv("ICESLAB_E4_AWG_OUTAGE") == "1" && (step == "lease-replayed" || step == "lease-withdrawn" || step == "lease-finish") {
		expected += 2
	}
	if c.attempts.Load() != expected {
		t.Fatalf("unexpected delivery count at %s", step)
	}
	if c.probes.Load() != 4 || c.ready.Load() != 3 {
		t.Fatal("unexpected readiness proof count")
	}
	if v2, v3 := c.v2.Load(), c.applied.Load(); v2 != 0 || v3 != applied {
		t.Fatalf("unexpected AWG HTTP counts at %s, v2=%d successful v3=%d want=%d", step, v2, v3, applied)
	}
}

type e4AWGLeaseResponse struct {
	http.ResponseWriter
	applied *atomic.Uint64
	wrote   bool
}

func (w *e4AWGLeaseResponse) WriteHeader(status int) {
	if !w.wrote && status >= 200 {
		w.wrote = true
		if status == http.StatusOK {
			w.applied.Add(1)
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func checkE4AWGLeasePeers(t *testing.T, conf, key string, d personalBridgeDir, step string, ips []string) {
	t.Helper()
	parts := strings.Split(conf, "\n[Peer]\n")
	if len(parts) != len(ips)+1 {
		t.Fatalf("wrong peer count at %s", step)
	}
	iface := parts[0] + "\n"
	if !strings.HasPrefix(iface, "[Interface]\n") ||
		!strings.Contains(iface, "\nPrivateKey = "+key+"\n") ||
		!strings.Contains(iface, "\nAddress = 10.77.0.1/24\n") ||
		!strings.Contains(iface, "\nListenPort = 51820\n") {
		t.Fatalf("unexpected leased AWG interface at %s", step)
	}
	peers := make(map[string]string, len(ips))
	for _, part := range parts[1:] {
		peer := "\n" + part + "\n"
		ip, key := e4AWGLeasePeerField(peer, "AllowedIPs"), e4AWGLeasePeerField(peer, "PublicKey")
		if ip == "" || key == "" || peers[ip] != "" {
			t.Fatalf("invalid or duplicate AWG peer at %s", step)
		}
		if ip == "10.77.0.12/32" {
			sum := sha256.Sum256([]byte(key))
			want := string(d.read(t, "psk-"+hex.EncodeToString(sum[:])))
			if e4AWGLeasePeerField(peer, "PresharedKey") != want {
				t.Fatalf("missing or wrong protected peer key at %s", step)
			}
		} else if strings.Contains(peer, "PresharedKey") {
			t.Fatalf("unexpected peer key at %s", step)
		}
		peers[ip] = key
	}
	for _, ip := range ips {
		public := peers[ip+"/32"]
		if public == "" {
			t.Fatalf("missing expected AWG peer at %s", step)
		}
		sum := sha256.Sum256([]byte(public))
		awgBridgeWrite(t, string(d), step+"-"+ip, hex.EncodeToString(sum[:]))
	}
}

func e4AWGLeasePeerField(peer, name string) string {
	prefix := "\n" + name + " = "
	if strings.Count(peer, prefix) != 1 {
		return ""
	}
	_, tail, _ := strings.Cut(peer, prefix)
	value, _, _ := strings.Cut(tail, "\n")
	return value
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
