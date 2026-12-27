package nativegre

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestLinuxGRELinkOwnedNamespace(t *testing.T) {
	testGRELinkNamespace(t, false)
}

func TestLinuxGRELinkInterruptedNamespace(t *testing.T) {
	testGRELinkNamespace(t, true)
}

func testGRELinkNamespace(t *testing.T, interrupted bool) {
	t.Helper()
	if os.Getenv("ICESLAB_GRE_LINK_LIVE") != "1" {
		t.Skip("requires a disposable unprivileged user/net namespace and preloaded GRE")
	}
	ns := requireOwnedGRETestNamespace(t)
	ctx := t.Context()
	if !greAlreadyAvailable() || !availableDummyDriver() {
		t.Fatal("GRE and dummy support must already be available")
	}

	const underlay = "ng-test-under"
	f := testFixture()
	greTestIP(t, "link", "add", "name", underlay, "type", "dummy")
	greTestIP(t, "address", "add", f.plan.Entry.Outer.String()+"/32", "dev", underlay, "noprefixroute")
	greTestIP(t, "link", "set", "dev", underlay, "up")
	iface, err := net.InterfaceByName(underlay)
	if err != nil {
		t.Fatal(err)
	}
	f.now = time.Now().UTC()
	f.plan.IssuedAt, f.plan.ValidUntil = f.now, f.now.Add(30*time.Second)
	f.entry.Namespace, f.entry.ObservedAt, f.entry.Underlay.Interface = ns, f.now, iface.Index
	drawing, err := Compile(f.plan, f.pair, f.entry, f.exit.Claims, f.now)
	if err != nil {
		t.Fatal(err)
	}
	plan := drawing.Fence
	local := Endpoint{Namespace: ns, NodeID: plan.Owner.NodeID, Generation: plan.Owner.Generation}
	id := JournalIdentity{StoreID: testID(92), NodeID: local.NodeID, Namespace: ns}
	verifier, err := NewLinuxOwnedGRETunnel(local, id)
	if err != nil {
		t.Fatal(err)
	}
	driver, err := namespaceNFTCommand(ns)
	if err != nil {
		t.Fatal(err)
	}
	fence, err := NewLinuxNFTFence(local, id, driver, verifier)
	if err != nil {
		t.Fatal(err)
	}
	if err := fence.FenceClosed(ctx, plan); err != nil {
		t.Fatal(err)
	}
	var serial sync.Mutex
	backend, err := NewLinuxGRELink(local, id, func(ctx context.Context, target Endpoint, journal JournalIdentity, owner Owner, tunnel Tunnel, _ GRELinkAction) (func(), error) {
		if target != local || journal != id || owner != plan.Owner || tunnel != plan.Tunnel {
			return nil, ErrNativeGREConflict
		}
		serial.Lock()
		snapshot, err := fence.lookup(ctx, owner.Slot)
		if err != nil || snapshot.handle == 0 || snapshot.capsule.Plan.Owner != owner || snapshot.capsule.State != nftStaged || snapshot.lease {
			serial.Unlock()
			return nil, errors.Join(ErrNativeGREUnready, err)
		}
		// The test controls every device in this isolated namespace. It
		// creates no external link dependencies and installs no routes.
		return serial.Unlock, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	read, err := openGRENetlink(ctx, ns)
	if err != nil {
		t.Fatal(err)
	}
	defer read.close()
	mainBefore := greTestIP(t, "-4", "-j", "route", "show", "table", "main")
	if interrupted {
		checkInterruptedLink(t, backend, read, fence, plan)
		return
	}
	checkGRELinkCollision(t, backend, read, id, plan)

	index, err := backend.PrepareOwnedLink(ctx, plan.Owner, plan.Tunnel)
	if err != nil || index <= 0 {
		t.Fatalf("prepare real keyed GRE: %d, %v", index, err)
	}
	if again, err := backend.PrepareOwnedLink(ctx, plan.Owner, plan.Tunnel); err != nil || again != index {
		t.Fatalf("prepare replay replaced the device: %d, %v", again, err)
	}
	if got, err := verifier(ctx, plan.Owner, plan.Tunnel); err != nil || got != index {
		t.Fatalf("real GRE owner not confirmed: %d, %v", got, err)
	}
	for range 2 {
		if err := backend.RemoveOwnedLink(ctx, plan.Owner, plan.Tunnel); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := read.link(ctx, plan.Tunnel.Name, 0); !missingGRELink(err) {
		t.Fatalf("GRE link still exists: %v", err)
	}
	if _, err := read.link(ctx, "", iface.Index); err != nil ||
		greTestIP(t, "-4", "-j", "route", "show", "table", "main") != mainBefore {
		t.Fatalf("cleanup changed the underlay or main routes: %v", err)
	}
}

// Simulate the state after exclusive create and before the alias is
// acknowledged. Only discarding the entire private test namespace is safe.
func checkInterruptedLink(t *testing.T, backend *LinuxGRELink, read *greNetlink, fence *LinuxNFTFence, plan FencePlan) {
	t.Helper()
	ctx := t.Context()
	if err := read.create(ctx, plan.Tunnel, ""); err != nil {
		t.Fatal(err)
	}
	original, err := read.link(ctx, plan.Tunnel.Name, 0)
	if err != nil || !emptyGREOwnerMarker(original) || original.flags&syscall.IFF_UP != 0 {
		t.Fatalf("invalid interrupted fixture: %v", err)
	}
	if err := checkFreshGRELink(original, plan.Tunnel); err != nil {
		t.Fatal(err)
	}
	_, prepareErr := backend.PrepareOwnedLink(ctx, plan.Owner, plan.Tunnel)
	removeErr := backend.RemoveOwnedLink(ctx, plan.Owner, plan.Tunnel)
	for _, err := range []error{prepareErr, removeErr} {
		if !errors.Is(err, ErrGRELinkUnmarked) || !errors.Is(err, ErrNativeGREConflict) {
			t.Fatalf("unmarked link did not block operation: %v", err)
		}
	}
	if err := fence.OpenOwned(ctx, plan); !errors.Is(err, ErrGRELinkUnmarked) {
		t.Fatalf("unmarked link permit result: %v", err)
	}
	snap, err := fence.lookup(ctx, plan.Owner.Slot)
	if err != nil || snap.handle == 0 || snap.capsule.Plan.Owner != plan.Owner || snap.lease || snap.capsule.State != nftStaged {
		t.Fatal("packet fence lost after interrupted create")
	}
	left, err := read.link(ctx, plan.Tunnel.Name, 0)
	if err != nil || left.index != original.index || !emptyGREOwnerMarker(left) || left.flags != original.flags {
		t.Fatalf("unmarked link replaced or changed: %v", err)
	}
	if addrs, err := read.addresses(ctx, left.index); err != nil || len(addrs) != 0 {
		t.Fatal("address applied on unmarked link")
	}
}

func requireOwnedGRETestNamespace(t *testing.T) uint64 {
	t.Helper()
	for _, kind := range []string{"user", "net"} {
		parent := os.Getenv("ICESLAB_GRE_LINK_PARENT_" + strings.ToUpper(kind))
		current, err := os.Readlink("/proc/self/ns/" + kind)
		number, valid := strings.CutPrefix(parent, kind+":[")
		inode, numberErr := strconv.ParseUint(strings.TrimSuffix(number, "]"), 10, 64)
		if err != nil || !valid || !strings.HasSuffix(number, "]") || numberErr != nil || inode == 0 || current == parent {
			t.Fatalf("unsafe %s namespace", kind)
		}
	}
	uid, err := strconv.Atoi(os.Getenv("ICESLAB_GRE_LINK_PARENT_UID"))
	if err != nil || uid <= 0 || os.Geteuid() != 0 {
		t.Fatal("test must be launched by an ordinary user with unshare -Urn")
	}
	raw, err := os.ReadFile("/proc/self/uid_map")
	if err != nil || !slices.Equal(strings.Fields(string(raw)), []string{"0", strconv.Itoa(uid), "1"}) {
		t.Fatal("unexpected user namespace UID mapping")
	}
	for _, family := range []string{"-4", "-6"} {
		if greTestIP(t, family, "-j", "route", "show", "table", "all", "default") != "[]" {
			t.Fatal("default route in test namespace")
		}
	}
	info, err := os.Stat("/proc/self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	ns := info.Sys().(*syscall.Stat_t).Ino
	read, err := openGRENetlink(t.Context(), ns)
	if err != nil {
		t.Fatal(err)
	}
	defer read.close()
	ifaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	fallbacks := map[string]string{"gre0": "gre", "gretap0": "gretap", "erspan0": "erspan"}
	foundLo := false
	for _, iface := range ifaces {
		if iface.Name == "lo" {
			foundLo = true
			continue
		}
		want, ok := fallbacks[iface.Name]
		if !ok {
			t.Fatal("unexpected interface in test namespace")
		}
		checkGREFallback(t, read, iface, want)
	}
	if !foundLo {
		t.Fatal("test namespace has no loopback device")
	}
	return ns
}

func checkGREFallback(t *testing.T, read *greNetlink, iface net.Interface, kind string) {
	t.Helper()
	ctx := t.Context()
	link, err := read.link(ctx, "", iface.Index)
	if err != nil || link.flags&syscall.IFF_UP != 0 || len(link.attrs[syscall.IFLA_IFALIAS]) != 0 {
		t.Fatalf("unsafe kernel fallback state for %s: %v", kind, err)
	}
	info, err := parseGREAttrs(link.attrs[syscall.IFLA_LINKINFO], false)
	if err != nil || !netlinkString(info[iflaInfoKind], kind) {
		t.Fatalf("unexpected fallback link type: %v", err)
	}
	settings, err := parseGREAttrs(info[iflaInfoData], false)
	if err != nil || !optionalNetlinkU32(settings, greLocal, 0) || !optionalNetlinkU32(settings, greRemote, 0) ||
		!optionalNetlinkU32(settings, greIKey, 0) || !optionalNetlinkU32(settings, greOKey, 0) {
		t.Fatalf("unexpected configured fallback endpoints: %v", err)
	}
	addresses, err := read.addresses(ctx, iface.Index)
	if err != nil || len(addresses) != 0 {
		t.Fatalf("IPv4 addresses on fallback link: %v", err)
	}
	ipv6, err := read.ipv6Present(ctx, iface.Index)
	if err != nil || ipv6 {
		t.Fatalf("IPv6 addresses on fallback link: %v", err)
	}
}

func checkGRELinkCollision(t *testing.T, backend *LinuxGRELink, read *greNetlink, id JournalIdentity, plan FencePlan) {
	t.Helper()
	ctx := t.Context()
	name := plan.Tunnel.Name
	alias, err := GRETunnelAlias(id, plan.Owner, plan.Tunnel)
	if err != nil {
		t.Fatal(err)
	}
	greTestIP(t, "link", "add", "name", name, "type", "dummy")
	greTestIP(t, "link", "set", "dev", name, "alias", alias, "mtu", strconv.Itoa(plan.Tunnel.MTU))
	before, err := read.link(ctx, name, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backend.PrepareOwnedLink(ctx, plan.Owner, plan.Tunnel); !errors.Is(err, ErrNativeGREConflict) {
		t.Fatalf("accepted foreign dummy with an exact alias: %v", err)
	}
	if err := backend.RemoveOwnedLink(ctx, plan.Owner, plan.Tunnel); !errors.Is(err, ErrNativeGREConflict) {
		t.Fatalf("deleted or accepted foreign dummy: %v", err)
	}
	after, err := read.link(ctx, name, 0)
	if err != nil || before.index != after.index || before.flags != after.flags ||
		!netlinkString(after.attrs[syscall.IFLA_IFALIAS], alias) || !netlinkU32(after.attrs[syscall.IFLA_MTU], uint32(plan.Tunnel.MTU)) {
		t.Fatalf("foreign dummy changed: %v", err)
	}
	greTestIP(t, "link", "delete", "dev", name)
}

func greTestIP(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "/usr/sbin/ip", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("isolated ip %s: %v: %s", strings.Join(args, " "), err, out)
	}
	// Keep netlink/ip output private and compare only synthetic state.
	if slices.Contains(args, "-j") && !json.Valid(out) {
		t.Fatal("isolated ip returned invalid JSON")
	}
	return strings.TrimSpace(string(out))
}
