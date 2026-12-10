package amneziawg

import (
	"os"
	"path/filepath"
	"testing"
)

func TestManagedAWGPathsAbsent(t *testing.T) {
	// All device and configuration entries below are local test files.
	root := t.TempDir()
	iface := "wgcustom"
	for _, dir := range []string{"etc", "sys/class/net"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if !managedPathsAbsent(root, iface) {
		t.Fatal("missing config directory on clean node")
	}
	for _, bad := range []string{"", ".", "../elsewhere", "x/y", V3Interface} {
		if managedPathsAbsent(root, bad) {
			t.Fatalf("invalid main interface %q", bad)
		}
	}
	top := filepath.Join(root, "etc/amnezia")
	if err := os.Symlink(filepath.Join(root, "missing"), top); err != nil {
		t.Fatal(err)
	}
	if managedPathsAbsent(root, iface) {
		t.Fatal("accepted a dangling config directory")
	}
	if err := os.Remove(top); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(top, "amneziawg")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{iface, V3Interface} {
		cfg := filepath.Join(dir, name+".conf")
		for _, p := range []string{filepath.Join(root, "sys/class/net", name), cfg, peerStatePath(cfg)} {
			if err := os.WriteFile(p, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if managedPathsAbsent(root, iface) {
				t.Fatalf("ignored %s", p)
			}
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !managedPathsAbsent(root, iface) {
		t.Fatal("empty managed paths were not recognized")
	}
}

func TestManagedAWGNamespaceProof(t *testing.T) {
	// Represent a systemd node and a service mount view with local paths.
	// The loopback, sysfs magic and namespace identity checks use real Linux
	// kernel objects; neither network links nor system configuration change.
	root := t.TempDir()
	host := t.TempDir()
	for _, d := range []string{root, host} {
		for _, path := range []string{"etc", "sys/class"} {
			if err := os.MkdirAll(filepath.Join(d, path), 0700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink("/sys/class/net", filepath.Join(d, "sys/class/net")); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"proc/self/ns", "proc/1/ns", "run/systemd"} {
		if err := os.MkdirAll(filepath.Join(root, path), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"proc/self/ns/net", "proc/1/ns/net"} {
		if err := os.Symlink("/proc/self/ns/net", filepath.Join(root, path)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(host, filepath.Join(root, "proc/1/root")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "proc/1/comm"), []byte("systemd\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// A real host running the managed 3.1 interface cannot prove absence.
	if _, err := os.Stat("/sys/class/net/awg3"); !os.IsNotExist(err) {
		t.Skip("AWG3 exists in this namespace")
	}
	if !managedNamespaceAbsent(root, "fixtureawg0") {
		t.Fatal("clean authoritative node not confirmed")
	}
	dir := filepath.Join(host, "etc/amnezia/amneziawg")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "awg3.state.json")
	if err := os.WriteFile(p, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if managedNamespaceAbsent(root, "fixtureawg0") {
		t.Fatal("masked host peer state ignored")
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "run/systemd/container"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if managedNamespaceAbsent(root, "fixtureawg0") {
		t.Fatal("private container certified node absence")
	}
}

func TestManagedAWGAbsenceProbe(t *testing.T) {
	// Opt-in expectation for integration runs in a known node namespace.
	// The probe only reads sysfs and path metadata.
	got := ManagedInterfacesAbsent("awg0")
	t.Logf("confirmed absent in this namespace: %t", got)
	if expected := os.Getenv("ICESLAB_TEST_AWG_ABSENT"); expected != "" && (expected == "1") != got {
		t.Fatalf("AWG absence proof = %t, expected %q", got, expected)
	}
}
