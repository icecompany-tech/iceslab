package nativegre

import (
	"bufio"
	"compress/gzip"
	"errors"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestGREOwnerDummyNamespace(t *testing.T) {
	if os.Getenv("ICESLAB_GRE_OWNER_LIVE") != "1" {
		t.Skip("requires an isolated namespace created by an unprivileged user")
	}
	for _, kind := range []string{"net", "user"} {
		parent := os.Getenv("ICESLAB_GRE_OWNER_PARENT_" + strings.ToUpper(kind))
		current, err := os.Readlink("/proc/self/ns/" + kind)
		if err != nil || !strings.HasPrefix(parent, kind+":[") || current == parent {
			t.Fatalf("unsafe %s namespace", kind)
		}
	}
	readMap, err := os.ReadFile("/proc/self/uid_map")
	mapping := strings.Fields(string(readMap))
	parentUID, uidErr := strconv.Atoi(os.Getenv("ICESLAB_GRE_OWNER_PARENT_UID"))
	if err != nil || uidErr != nil || parentUID <= 0 || os.Geteuid() != 0 ||
		!slices.Equal(mapping, []string{"0", strconv.Itoa(parentUID), "1"}) {
		t.Fatal("unsafe user namespace UID map")
	}
	if !availableDummyDriver() {
		t.Fatal("dummy driver is neither built in nor already loaded")
	}
	ifaces, err := net.Interfaces()
	if err != nil || len(ifaces) != 1 || ifaces[0].Name != "lo" {
		t.Fatal("unsafe initial interface inventory")
	}
	runIP := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), "/usr/sbin/ip", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("isolated ip %s: %v: %s", strings.Join(args[:3], " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	for _, family := range []string{"-4", "-6"} {
		if runIP(family, "-j", "route", "show", "default") != "[]" {
			t.Fatal("unsafe default route")
		}
	}
	priorRoutes := runIP("-4", "-j", "route", "show", "table", "main")
	info, err := os.Stat("/proc/self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	ns := info.Sys().(*syscall.Stat_t).Ino
	local, id, owner, tunnel := ownerFixture(t)
	local.Namespace, id.Namespace, owner.Namespace = ns, ns, ns
	tunnel.UnderlayIndex = ifaces[0].Index
	alias, err := GRETunnelAlias(id, owner, tunnel)
	if err != nil {
		t.Fatal(err)
	}
	runIP("link", "add", "name", tunnel.Name, "type", "dummy")
	runIP("link", "set", "dev", tunnel.Name, "mtu", strconv.Itoa(tunnel.MTU), "alias", alias, "up")
	runIP("address", "add", tunnel.LocalInner.String(), "dev", tunnel.Name, "noprefixroute")

	read, err := openGRENetlink(t.Context(), ns)
	if err != nil {
		t.Fatal(err)
	}
	defer read.close()
	before, err := read.link(t.Context(), tunnel.Name, 0)
	if err != nil {
		t.Fatal(err)
	}
	inner, err := read.addresses(t.Context(), before.index)
	if err != nil || len(inner) != 1 || inner[0].local != tunnel.LocalInner.Addr() ||
		inner[0].prefix != tunnel.LocalInner.Bits() || inner[0].flags&(ifaPermanent|ifaNoPrefixRoute) != ifaPermanent|ifaNoPrefixRoute ||
		!netlinkString(before.attrs[syscall.IFLA_IFALIAS], alias) || !netlinkU32(before.attrs[syscall.IFLA_MTU], uint32(tunnel.MTU)) {
		t.Fatalf("kernel did not report the exact dummy fixture: %v", err)
	}
	owned, err := NewLinuxOwnedGRETunnel(local, id)
	if err != nil {
		t.Fatal(err)
	}
	index, err := owned(t.Context(), owner, tunnel)
	if index != 0 || !errors.Is(err, ErrNativeGREConflict) || !strings.Contains(err.Error(), "unexpected GRE link type") {
		t.Fatalf("same-name, same-owner dummy passed or had ambiguous status: %d, %v", index, err)
	}
	after, err := read.link(t.Context(), "", before.index)
	if err != nil || after.index != before.index || after.flags != before.flags || after.hardware != before.hardware ||
		!netlinkString(after.attrs[syscall.IFLA_IFALIAS], alias) || !netlinkU32(after.attrs[syscall.IFLA_MTU], uint32(tunnel.MTU)) ||
		runIP("-4", "-j", "route", "show", "table", "main") != priorRoutes {
		t.Fatalf("read-only verifier changed kernel state: %v", err)
	}
	addrs, err := read.addresses(t.Context(), after.index)
	if err != nil || !slices.Equal(inner, addrs) {
		t.Fatalf("read-only verifier changed fixture addresses: %v", err)
	}
	if _, err := openGRENetlink(t.Context(), ns+1); !errors.Is(err, ErrNativeGREConflict) {
		t.Fatalf("reader accepted the wrong namespace: %v", err)
	}
}

func availableDummyDriver() bool {
	if state, err := os.ReadFile("/sys/module/dummy/initstate"); err == nil && strings.TrimSpace(string(state)) == "live" {
		return true
	}
	file, err := os.Open("/proc/config.gz")
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	decoded, err := gzip.NewReader(file)
	if err != nil {
		return false
	}
	defer func() { _ = decoded.Close() }()
	scanner := bufio.NewScanner(decoded)
	for scanner.Scan() {
		if scanner.Text() == "CONFIG_DUMMY=y" {
			return true
		}
	}
	return false
}
