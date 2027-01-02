package addressinventory

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

const (
	ip01Device = "ip01vlan"
	ip01A      = "192.0.2.10"
	ip01B      = "192.0.2.11"
	ip01R1     = "192.0.2.20"
	ip01R2     = "192.0.2.21"
	ip01NAT1   = "198.51.100.10"
	ip01NAT2   = "198.51.100.11"
	ip01NAT3   = "198.51.100.12"
)

// TestIP01LinuxNamespaces must be launched by run-ip01-netns.sh. Its TLS
// responders simulate NAT mappings using each real TCP peer's source address.
func TestIP01LinuxNamespaces(t *testing.T) {
	if os.Getenv("ICESLAB_IP01_NAMESPACE_TEST") != "1" {
		t.Skip("opt-in: use run-ip01-netns.sh")
	}
	requireIP01Isolation(t)
	ip01IP(t, "link", "set", "lo", "up")
	ip01IP(t, "link", "add", "ip01base", "type", "veth", "peer", "name", "ip01peer")
	ip01IP(t, "link", "set", "ip01base", "up")
	ip01IP(t, "link", "set", "ip01peer", "up")
	ip01IP(t, "link", "add", "link", "ip01base", "name", ip01Device, "type", "vlan", "id", "101")
	ip01IP(t, "link", "set", ip01Device, "up")
	for _, source := range []string{ip01A, ip01B} {
		ip01IP(t, "addr", "add", source+"/24", "dev", ip01Device)
	}
	for _, reflector := range []string{ip01R1, ip01R2} {
		ip01IP(t, "addr", "add", reflector+"/32", "scope", "host", "dev", ip01Device)
	}
	mainRoutes := ip01IP(t, "-j", "-4", "route", "show", "table", "main")
	if bytes.Equal(bytes.TrimSpace(mainRoutes), []byte("[]")) {
		t.Fatal("fixture has no main route to preserve")
	}
	assertIP01NoDefault(t)

	certificate, trust := ip01Certificate(t)
	var changedNAT atomic.Bool
	startReflector := func(ip string) string {
		listener, err := net.Listen("tcp4", ip+":0")
		if err != nil {
			t.Fatal(err)
		}
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			peer, err := netip.ParseAddrPort(r.RemoteAddr)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			switch peer.Addr().String() {
			case ip01A:
				if changedNAT.Load() {
					_, _ = io.WriteString(w, ip01NAT3)
				} else {
					_, _ = io.WriteString(w, ip01NAT1)
				}
			case ip01B:
				_, _ = io.WriteString(w, ip01NAT2)
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		}))
		_ = server.Listener.Close()
		server.Listener = listener
		server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
		server.StartTLS()
		t.Cleanup(server.Close)
		return server.URL
	}
	reflectors, err := parseReflectors(fmt.Sprintf(`[{"id":"r1","url":%q},{"id":"r2","url":%q}]`, startReflector(ip01R1), startReflector(ip01R2)))
	if err != nil {
		t.Fatal(err)
	}
	node := uuid.New()
	startInventory := func(interval time.Duration, watchNetwork bool) (*Inventory, func()) {
		inventory := newSystemInventory(node, reflectors)
		inventory.interval = interval
		if !watchNetwork {
			// The NAT-only phase must refresh on the timer, even if bringing up
			// the fixture caused unrelated asynchronous kernel events.
			inventory.watch = nil
		}
		// Supply only the ephemeral TLS trust roots. Collection, watches, source
		// selection, SO_BINDTODEVICE and HTTPS all use the normal code.
		inventory.observe = func(ctx context.Context, r reflector, s sourceAddress) (netip.Addr, error) {
			return measure(ctx, r, s, dialBound, trust)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			inventory.Run(ctx, slog.New(slog.DiscardHandler))
		}()
		stop := func() {
			cancel()
			<-done
		}
		t.Cleanup(stop)
		return inventory, stop
	}

	control := ip01ControlStream(t)
	fast, stopFast := startInventory(300*time.Millisecond, false)
	start := ip01WaitSnapshot(t, fast, func(s dto.AddressSnapshot) bool {
		return ip01Observed(s, ip01A, ip01NAT1) && ip01Observed(s, ip01B, ip01NAT2)
	})
	changedNAT.Store(true)
	afterNAT := ip01WaitSnapshot(t, fast, func(s dto.AddressSnapshot) bool {
		return ip01Observed(s, ip01A, ip01NAT3) && ip01Observed(s, ip01B, ip01NAT2)
	})
	stopFast()
	if ip01Address(start, ip01A).ID != ip01Address(afterNAT, ip01A).ID ||
		start.Generation != afterNAT.Generation || !slices.Equal(start.Routes, afterNAT.Routes) ||
		ip01Revision(t, afterNAT) <= ip01Revision(t, start) {
		t.Fatal("reflector-only mapping change altered source identity or routes")
	}

	// The hour-long refresh interval makes periodic polling unable to satisfy
	// either event assertion within the test deadline.
	events, _ := startInventory(time.Hour, true)
	before := ip01WaitSnapshot(t, events, func(s dto.AddressSnapshot) bool {
		return ip01Observed(s, ip01A, ip01NAT3) && ip01Observed(s, ip01B, ip01NAT2)
	})
	count := control.Load()
	ip01IP(t, "addr", "del", ip01B+"/24", "dev", ip01Device)
	removed := ip01WaitSnapshot(t, events, func(s dto.AddressSnapshot) bool {
		return ip01Address(s, ip01B).ID == "" && ip01Observed(s, ip01A, ip01NAT3)
	})
	ip01Wait(t, func() bool { return control.Load() > count }, "control stream after address removal")
	if ip01Revision(t, removed) <= ip01Revision(t, before) || !bytes.Equal(mainRoutes, ip01IP(t, "-j", "-4", "route", "show", "table", "main")) {
		t.Fatal("address removal disturbed the main routing table")
	}
	count = control.Load()
	ip01IP(t, "addr", "add", ip01B+"/24", "dev", ip01Device)
	restored := ip01WaitSnapshot(t, events, func(s dto.AddressSnapshot) bool {
		return ip01Observed(s, ip01A, ip01NAT3) && ip01Observed(s, ip01B, ip01NAT2)
	})
	ip01Wait(t, func() bool { return control.Load() > count }, "control stream after address restoration")
	if ip01Revision(t, restored) <= ip01Revision(t, removed) || restored.Generation != before.Generation ||
		ip01Address(before, ip01B).ID != ip01Address(restored, ip01B).ID ||
		!slices.Equal(before.Routes, restored.Routes) ||
		!bytes.Equal(mainRoutes, ip01IP(t, "-j", "-4", "route", "show", "table", "main")) {
		t.Fatal("address restoration did not preserve identity and routes")
	}
	assertIP01NoDefault(t)
	t.Log("both reflectors observed both bound sources; simulated NAT changed without a route/address change")
	t.Log("rtnetlink removed and restored a source while the same TCP control connection stayed live")
}

func requireIP01Isolation(t *testing.T) {
	t.Helper()
	for _, kind := range []string{"user", "net"} {
		name := strings.ToUpper(kind)
		parent := os.Getenv("ICESLAB_IP01_PARENT_" + name + "_NS")
		want := os.Getenv("ICESLAB_IP01_TEST_" + name + "_NS")
		active, err := os.Readlink("/proc/self/ns/" + kind)
		pattern := regexp.MustCompile(`^` + kind + `:\[[0-9]+\]$`)
		if err != nil || !pattern.MatchString(parent) || !pattern.MatchString(want) || active != want || active == parent {
			t.Fatal("refusing to configure the fixture outside the verified child namespaces")
		}
	}
	uidMap, err := os.ReadFile("/proc/self/uid_map")
	fields := strings.Fields(string(uidMap))
	if err != nil || os.Geteuid() != 0 || len(fields) != 3 || fields[0] != "0" || fields[1] == "0" || fields[2] != "1" {
		t.Fatal("fixture requires a single non-root UID mapped to child root")
	}
	var links []struct {
		Name string `json:"ifname"`
	}
	if err := json.Unmarshal(ip01IP(t, "-j", "link", "show"), &links); err != nil || len(links) != 1 || links[0].Name != "lo" {
		t.Fatal("fixture namespace does not contain only loopback")
	}
	assertIP01NoDefault(t)
}

func assertIP01NoDefault(t *testing.T) {
	t.Helper()
	for _, family := range []string{"-4", "-6"} {
		var routes []struct {
			Destination string `json:"dst"`
		}
		if err := json.Unmarshal(ip01IP(t, "-j", family, "route", "show", "table", "all"), &routes); err != nil {
			t.Fatal("cannot verify isolated routing table")
		}
		for _, route := range routes {
			if route.Destination == "default" || route.Destination == "0.0.0.0/0" || route.Destination == "::/0" {
				t.Fatal("refusing to run with a default route")
			}
		}
	}
}

func ip01IP(t *testing.T, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ip", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("fixture ip %v: %v: %s", args, err, out)
	}
	return out
}

func ip01Certificate(t *testing.T) (tls.Certificate, *tls.Config) {
	t.Helper()
	public, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal("cannot generate ephemeral reflector key")
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP(ip01R1), net.ParseIP(ip01R2)},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, public, key)
	if err != nil {
		t.Fatal("cannot issue ephemeral reflector certificate")
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal("cannot read ephemeral reflector certificate")
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key},
		&tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
}

func ip01ControlStream(t *testing.T) *atomic.Uint64 {
	t.Helper()
	l, err := net.Listen("tcp4", ip01R1+":0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	source := sourceAddress{interfaceName: ip01Device, prefix: netip.MustParsePrefix(ip01A + "/24")}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	c, err := dialBound(ctx, source, l.Addr().(*net.TCPAddr).AddrPort())
	if err != nil {
		t.Fatal(err)
	}
	// A missing binding must not silently route over some other interface.
	wrong := source
	wrong.interfaceName = "ip01missing"
	if bad, err := dialBound(ctx, wrong, l.Addr().(*net.TCPAddr).AddrPort()); err == nil {
		_ = bad.Close()
		_ = c.Close()
		t.Fatal("invalid interface did not stop dial")
	}
	server, err := l.Accept()
	if err != nil {
		_ = c.Close()
		t.Fatal(err)
	}
	if server.RemoteAddr().(*net.TCPAddr).AddrPort().Addr().String() != ip01A {
		_ = server.Close()
		_ = c.Close()
		t.Fatal("control connection used the wrong source")
	}
	var count atomic.Uint64
	stop := make(chan struct{})
	done := make(chan error, 1)
	echoDone := make(chan struct{})
	go func() {
		defer close(echoDone)
		_, _ = io.Copy(server, server)
	}()
	go func() {
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				done <- nil
				return
			case <-ticker.C:
				var reply [1]byte
				if err := c.SetDeadline(time.Now().Add(time.Second)); err != nil {
					done <- err
					return
				}
				if _, err := c.Write([]byte{0x42}); err != nil {
					done <- err
					return
				}
				if _, err := io.ReadFull(c, reply[:]); err != nil || reply[0] != 0x42 {
					done <- fmt.Errorf("echo did not return the control byte: %v", err)
					return
				}
				count.Add(1)
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		err := <-done
		_ = c.Close()
		_ = server.Close()
		<-echoDone
		if err != nil {
			t.Errorf("control stream did not stay live: %v", err)
		}
	})
	ip01Wait(t, func() bool { return count.Load() > 0 }, "initial control echo")
	return &count
}

func ip01Address(s dto.AddressSnapshot, ip string) dto.AddressObservation {
	for _, a := range s.Addresses {
		if a.LocalIP == ip && a.Interface == ip01Device {
			return a
		}
	}
	return dto.AddressObservation{}
}

func ip01Observed(s dto.AddressSnapshot, local, public string) bool {
	a := ip01Address(s, local)
	want := []dto.AddressProbe{{Observer: "r1", PublicIP: public, Status: "ok"}, {Observer: "r2", PublicIP: public, Status: "ok"}}
	return a.Up && a.Kind == "host" && slices.Equal(a.Observations, want)
}

func ip01Revision(t *testing.T, s dto.AddressSnapshot) uint64 {
	t.Helper()
	n, err := strconv.ParseUint(s.Revision, 10, 64)
	if err != nil || n == 0 {
		t.Fatal("invalid snapshot revision")
	}
	return n
}

func ip01WaitSnapshot(t *testing.T, i *Inventory, match func(dto.AddressSnapshot) bool) dto.AddressSnapshot {
	t.Helper()
	var result dto.AddressSnapshot
	ip01Wait(t, func() bool {
		var ok bool
		result, ok = i.Snapshot()
		return ok && match(result)
	}, "matching inventory snapshot")
	return result
}

func ip01Wait(t *testing.T, condition func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(15 * time.Millisecond)
	}
}
