//go:build linux

package contract

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// This process has no database or agent client. It sees only the original
// five published VLESS IDs and phase markers, including during the retry.
func TestNoAdsQueueClients(t *testing.T) {
	if os.Getenv("ICESLAB_NO_ADS_QUEUE") != "1" {
		t.Skip("isolated queue runner only")
	}
	dir := os.Getenv("HOME")
	ns, e := os.Readlink("/proc/self/ns/net")
	parent := os.Getenv("ICESLAB_NO_ADS_PARENT")
	ifaces, err := net.Interfaces()
	fi, stat := os.Lstat(dir)
	if e != nil || parent == "" || ns == parent || err != nil || len(ifaces) != 1 || ifaces[0].Name != "lo" || stat != nil || !fi.IsDir() || fi.Mode().Perm() != 0700 || !filepath.IsAbs(dir) {
		t.Fatal("invalid queue clients")
	}
	var associations heldUDPSet
	wait := func(name string) {
		t.Helper()
		end := time.Now().Add(85 * time.Second)
		for time.Now().Before(end) {
			if _, e := os.Lstat(filepath.Join(dir, "abort")); e == nil {
				t.Fatal("queue panel aborted")
			}
			fi, err := os.Lstat(filepath.Join(dir, name))
			if err == nil && fi.Mode() == 0600 {
				return
			}
			if !os.IsNotExist(err) {
				t.Fatal("invalid queue marker")
			}
			associations.maintain(t, name)
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("missing queue marker %s", name)
	}
	write := func(name string, p []byte) {
		t.Helper()
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal("queue signal")
		}
		_, err = f.Write(p)
		if f.Close() != nil || err != nil {
			t.Fatal("queue signal write")
		}
	}
	wait("setup")
	var cfg struct {
		Issued   map[string]string
		Password string
	}
	wait("clients")
	raw, err := os.ReadFile(filepath.Join(dir, "clients"))
	if err != nil || json.Unmarshal(raw, &cfg) != nil || len(cfg.Issued) != 5 || cfg.Password == "" {
		t.Fatal("invalid client material")
	}
	resolver, saw := profileDoH(t, dir)
	udp := newProfileDatagrams(t, cfg.Issued, saw, true)
	probe, hold := profileProbes(t, t.Context(), cfg.Issued, cfg.Password, saw, udp)
	write("dns", resolver)
	write("listening", nil)
	wait("roster.waiting")
	// The live entry must already be listening. Neither a working
	// VLESS identity nor a Direct shortcut is allowed before /addUsers.
	for deadline := time.Now().Add(3 * time.Second); ; {
		conn, e := net.DialTimeout("tcp4", "127.0.0.1:12443", 150*time.Millisecond)
		if e == nil {
			_ = conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("missing entry before roster")
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, tag := range []string{"A0001", "A0002", "A1701", "A1702", "B0001"} {
		probe(tag, "google.test", "")
	}
	probe("B0001", "blocked.google.test", "")
	write("roster.denied", nil)
	var special, shortcut, ordinary, neighbor, first, second *heldProfile
	outage := os.Getenv("ICESLAB_NO_ADS_OUTAGE") == "1"
	for _, s := range []struct{ phase, plain1, plain2, variant1, variant2 string }{
		{"fresh", "2-p0", "2-p0", "", ""},
		{"initial", "2-p0", "2-p0", "", ""},
		{"granted", "2-p0", "2-p0", "2-p23", "2-p23"},
		{"pending", "", "", "", ""},
		{"pending-late", "", "", "", ""},
		{"restricted", "", "2-p0", "", "2-p23"},
		{"offline", "", "2-p0", "", ""},
		{"offline-again", "", "2-p0", "", ""},
		{"revoked", "", "2-p0", "", ""},
		{"final", "2-p0", "2-p0", "", ""},
		{"owned", "2-p0", "2-p0", "", ""},
	} {
		if outage && (s.phase == "pending" || s.phase == "pending-late") || !outage && (s.phase == "offline" || s.phase == "offline-again") {
			continue
		}
		wait(s.phase)
		if s.phase == "pending-late" && os.Getenv("ICESLAB_NO_ADS_RECOVERY") == "1" {
			s.plain2, s.variant2 = "2-p0", "2-p23"
		}
		probe("B0001", "google.test", "1-p0")
		probe("A0001", "google.test", s.plain1)
		probe("A0002", "google.test", s.plain2)
		probe("A1701", "google.test", s.variant1)
		if s.phase == "offline" || s.phase == "offline-again" {
			probe("A1702", "google.test", "deny-"+s.phase)
		} else {
			probe("A1702", "google.test", s.variant2)
		}
		probe("A1701", "blocked.google.test", "")
		probe("A1702", "blocked.google.test", "")
		probe("B0001", "blocked.google.test", "direct")
		if s.phase == "fresh" {
			checkFirstPlainClosure(t, udp, probe, hold, func() {
				write("fresh.checked", nil)
				wait("first-cut")
			}, nil, func() {
				write("first-cut.checked", nil)
				wait("first-back")
			})
			write("first-back.checked", nil)
			continue
		}
		if s.phase == "granted" {
			first = hold("A1701", "2-p23")
			second = hold("A1702", "2-p23")
			neighbor = hold("B0001", "1-p0")
		}
		if s.phase == "pending" || s.phase == "restricted" && outage {
			neighbor.check(t, false)
			first.check(t, true)
			second.check(t, !outage)
		}
		if s.phase == "restricted" {
			special = hold("A1702", "2-p23")
			shortcut = hold("A1702", "direct")
			ordinary = hold("A0002", "2-p0")
			neighbor.check(t, false)
		}
		if s.phase == "offline" || s.phase == "revoked" && !outage {
			stalled := os.Getenv("ICESLAB_NO_ADS_STALL") == "1"
			ordinary.check(t, stalled)
			neighbor.check(t, stalled)
			special.check(t, true)
			shortcut.check(t, true)
			if outage {
				second.check(t, true)
			}
		}
		associations.phase(t, udp, s.phase, outage, os.Getenv("ICESLAB_NO_ADS_STALL") == "1")
		udp.phase(t, s.phase, hold)
		write(s.phase+".checked", nil)
		if outage && s.phase == "owned" {
			t.Log("outage controls and post-reconnect checks complete")
		}
	}
}
