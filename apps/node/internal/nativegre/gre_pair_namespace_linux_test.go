package nativegre

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestLinuxGREPairNamespace drives the Linux GRE, RPDB and nft backends.
// The topology, authorization and clock agreement are fixtures.
// Only the initial process is launched manually, in an empty unshare -Urn.
func TestLinuxGREPairNamespace(t *testing.T) {
	runKernelPair(t)
}

// No renewal, timer callback, revoke or route deletion precedes the last
// packet. Kernel enforcement must stop the existing flow on its own.
func TestLinuxGREPairExpiryNamespace(t *testing.T) {
	runKernelPair(t)
}

// Simulate an early exit deadline. The entry keeps its full permit.
func TestLinuxGREPairExitExpiryNamespace(t *testing.T) {
	runKernelPair(t)
}

func exitExpiresFirst(t *testing.T) bool {
	return t.Name() == "TestLinuxGREPairExitExpiryNamespace"
}

func pairExpires(t *testing.T, side Side) bool {
	return t.Name() == "TestLinuxGREPairExpiryNamespace" || (side == ExitSide && exitExpiresFirst(t))
}

func pairTunnelPackets(t *testing.T, transmit bool) uint64 {
	t.Helper()
	name := tunnelName(testFixture().plan.LinkID)
	data, err := os.ReadFile("/proc/net/dev")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		iface, rest, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(iface) != name {
			continue
		}
		cols := strings.Fields(rest)
		if len(cols) != 16 {
			t.Fatal("unexpected tunnel counter layout")
		}
		column := 1
		if transmit {
			column = 9
		}
		v, err := strconv.ParseUint(cols[column], 10, 64)
		if err != nil {
			t.Fatal("invalid GRE counter")
		}
		return v
	}
	t.Fatal("missing GRE interface counters")
	return 0
}

func runKernelPair(t *testing.T) {
	if os.Getenv("ICESLAB_GRE_PAIR_LIVE") != "1" {
		t.Skip("requires an isolated namespace and preloaded GRE")
	}
	ns := requireOwnedGRETestNamespace(t)
	switch os.Getenv("ICESLAB_GRE_PAIR_ROLE") {
	case "exit", "observer":
		runPairPeer(t, ns)
	case "":
		runPairEntry(t, ns)
	default:
		t.Fatal("invalid GRE pair test role")
	}
}

type pairPeer struct {
	pid     string
	control net.Conn
	cmd     *exec.Cmd
}

func pairSocket(t *testing.T, file *os.File) net.Conn {
	t.Helper()
	c, err := net.FileConn(file)
	_ = file.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if err := c.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return c
}

func startPairPeer(t *testing.T, role string) pairPeer {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	child := os.NewFile(uintptr(fds[1]), "child")
	c := pairSocket(t, os.NewFile(uintptr(fds[0]), "parent"))
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^"+t.Name()+"$", "-test.timeout=25s")
	cmd.Env = append(os.Environ(), "ICESLAB_GRE_PAIR_ROLE="+role)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	cmd.ExtraFiles = []*os.File{child}
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNET, Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		_ = child.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	_ = child.Close()
	pairWait(t, c, 'R')
	return pairPeer{strconv.Itoa(cmd.Process.Pid), c, cmd}
}

func pairSend(t *testing.T, c net.Conn, phase byte) {
	t.Helper()
	if _, err := c.Write([]byte{phase}); err != nil {
		t.Fatalf("send %c: %v", phase, err)
	}
}

func pairWait(t *testing.T, c net.Conn, phase byte) {
	t.Helper()
	var got [1]byte
	if _, err := io.ReadFull(c, got[:]); err != nil || got[0] != phase {
		t.Fatalf("wait %c: %v", phase, err)
	}
}

func (p pairPeer) step(t *testing.T, phase byte) {
	t.Helper()
	pairSend(t, p.control, phase)
	pairWait(t, p.control, phase)
}

// Keep the failing assertion line in each phase. The CI runner reports
// source locations and known error classes, never the raw process log.
func runPairPeer(t *testing.T, ns uint64) {
	control := pairSocket(t, os.NewFile(3, "pair"))
	pairSend(t, control, 'R')
	pairWait(t, control, 'P')
	if os.Getenv("ICESLAB_GRE_PAIR_ROLE") == "observer" {
		observePairTraffic(t, control)
		return
	}
	pairUnderlay(t, "pairex", "192.0.2.2/30")
	for _, address := range pairExitAddresses {
		greTestIP(t, "addr", "add", address+"/24", "dev", "pairwan")
	}
	greTestIP(t, "link", "set", "pairwan", "up")
	// This process is a CLONE_NEWNET child with no shared host interfaces.
	if err := os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	open, closePath, remove := preparePairSide(t, ns, ExitSide)
	pairSend(t, control, 'P')
	pairWait(t, control, 'O')
	open()
	pairSend(t, control, 'O')
	var before uint64
	if exitExpiresFirst(t) {
		pairWait(t, control, 'S')
		before = pairTunnelPackets(t, false)
		pairSend(t, control, 'S')
	}
	pairWait(t, control, 'C')
	if exitExpiresFirst(t) && pairTunnelPackets(t, false) <= before {
		t.Fatal("denied probe did not reach exit GRE")
	}
	closePath()
	if !pairExpires(t, ExitSide) {
		// The saved rule still refers to the original ingress name.
		greTestIP(t, "link", "set", "pairwan", "down")
		greTestIP(t, "link", "set", "pairwan", "name", "wanretired")
	}
	remove()
	pairSend(t, control, 'C')
}

func observePairTraffic(t *testing.T, control net.Conn) {
	greTestIP(t, "addr", "add", "198.51.100.2/24", "dev", "pairobs")
	greTestIP(t, "link", "set", "pairobs", "up")
	conn, err := net.ListenPacket("udp4", "198.51.100.2:18112")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.ParseIP("198.51.100.2"), Port: 18113})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	pairSend(t, control, 'P')
	// Any delivery during the denied phases fails here independently of replies.
	var b [64]byte
	for _, sample := range []struct {
		marker byte
		source int
	}{{'A', 0}, {'B', 0}, {'C', 1}, {'D', 2}} {
		want := sample.marker
		if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Fatal(err)
		}
		n, addr, err := conn.ReadFrom(b[:])
		if err != nil || n != 1 || b[0] != want {
			t.Fatalf("unexpected delivery waiting for %c: %v", want, err)
		}
		host, _, err := net.SplitHostPort(addr.String())
		if err != nil || host != pairExitAddresses[sample.source] {
			t.Fatal("wrong exit SNAT")
		}
		if _, err := conn.WriteTo(b[:1], addr); err != nil {
			t.Fatal(err)
		}
	}
	if err := listener.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
		t.Fatal(err)
	}
	tcp, err := listener.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tcp.Close() }()
	host, _, err := net.SplitHostPort(tcp.RemoteAddr().String())
	if err != nil || host != "198.51.100.9" {
		t.Fatal("wrong TCP SNAT")
	}
	if _, err := tcp.Write([]byte("ok")); err != nil {
		t.Fatal(err)
	}
	pairWait(t, control, 'C')
	if err := conn.SetReadDeadline(time.Now().Add(150 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := conn.ReadFrom(b[:]); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("unexpected delivery after close: %v", err)
	}
	pairSend(t, control, 'C')
}

func runPairEntry(t *testing.T, ns uint64) {
	t.Setenv("ICESLAB_GRE_PAIR_START", time.Now().UTC().Format(time.RFC3339Nano))
	ex := startPairPeer(t, "exit")
	obs := startPairPeer(t, "observer")
	greTestIP(t, "link", "add", "pairwire", "type", "veth", "peer", "name", "pairwire", "netns", ex.pid)
	greTestIP(t, "link", "add", "pairwan", "netns", ex.pid, "type", "veth", "peer", "name", "pairobs", "netns", obs.pid)
	pairUnderlay(t, "pairin", "192.0.2.1/30")
	greTestIP(t, "link", "set", "lo", "up")
	for _, address := range pairSources {
		greTestIP(t, "addr", "add", address+"/32", "dev", "lo")
	}
	obs.step(t, 'P')
	ex.step(t, 'P')
	open, closePath, remove := preparePairSide(t, ns, EntrySide)
	// Three simultaneous client sockets share the same port and destination.
	var clients []*net.UDPConn
	for _, src := range pairSources {
		conn, err := net.DialUDP("udp4", &net.UDPAddr{IP: net.ParseIP(src), Port: 28003}, &net.UDPAddr{IP: net.ParseIP("198.51.100.2"), Port: 18112})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		clients = append(clients, conn)
	}
	send := func(index int, marker byte, allowed bool) {
		conn := clients[index]
		t.Helper()
		if err := conn.SetDeadline(time.Now().Add(2500 * time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		_, err := conn.Write([]byte{marker})
		if !allowed && errors.Is(err, syscall.EPERM) {
			return
		}
		if err != nil {
			t.Fatalf("send %c: %v", marker, err)
		}
		var reply [32]byte
		n, err := conn.Read(reply[:])
		if !allowed && errors.Is(err, os.ErrDeadlineExceeded) {
			return
		}
		if !allowed || err != nil || n != 1 || reply[0] != marker {
			t.Fatalf("packet %c allowed=%t: %v", marker, allowed, err)
		}
	}
	send(0, 'P', false)
	ex.step(t, 'O')
	send(0, 'E', false)
	open()
	send(0, 'A', true)
	send(0, 'B', true)
	send(1, 'C', true)
	send(2, 'D', true)
	verifyPairTCPAndICMP(t)
	if pairExpires(t, ExitSide) {
		start, err := time.Parse(time.RFC3339Nano, os.Getenv("ICESLAB_GRE_PAIR_START"))
		if err != nil {
			t.Fatal(err)
		}
		cutoff := start.Add(pairExpiry)
		if !time.Now().Before(cutoff) {
			t.Fatal("positive probes outlived the test permit")
		}
		time.Sleep(time.Until(cutoff) + 150*time.Millisecond)
		var before uint64
		if exitExpiresFirst(t) {
			ex.step(t, 'S')
			before = pairTunnelPackets(t, true)
		}
		send(0, 'X', false)
		if exitExpiresFirst(t) && pairTunnelPackets(t, true) <= before {
			t.Fatal("entry failed to transmit the exit expiry probe")
		}
		closePath()
	} else {
		closePath()
		// Keep the route and the exit open for this established-flow check.
		send(0, 'X', false)
	}
	remove()
	ex.step(t, 'C')
	obs.step(t, 'C')
	for _, child := range []pairPeer{obs, ex} {
		if err := child.cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	}
}

func verifyPairTCPAndICMP(t *testing.T) {
	dial := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP("10.82.1.9")}, Timeout: 3 * time.Second}
	conn, err := dial.DialContext(t.Context(), "tcp4", "198.51.100.2:18113")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var data [2]byte
	if _, err := io.ReadFull(conn, data[:]); err != nil || string(data[:]) != "ok" {
		t.Fatalf("TCP reply: %v", err)
	}
	if err := exec.CommandContext(t.Context(), "ping", "-4", "-n", "-I", "10.82.1.9", "-c", "1", "-W", "2", "198.51.100.2").Run(); err != nil {
		t.Fatalf("ICMP reply: %v", err)
	}
}

func pairUnderlay(t *testing.T, name, addr string) {
	t.Helper()
	// A namespace-local bridge is the L3 underlay. Its veth port is just
	// the simulated wire and is never a trusted routing interface.
	greTestIP(t, "link", "add", name, "type", "bridge")
	greTestIP(t, "link", "set", "pairwire", "master", name)
	greTestIP(t, "link", "set", "pairwire", "up")
	greTestIP(t, "addr", "add", addr, "dev", name)
	greTestIP(t, "link", "set", name, "up")
}

const pairExpiry = 9 * time.Second

var pairSources = [...]string{"10.82.1.9", "10.82.1.10", "10.82.1.11"}
var pairExitAddresses = [...]string{"198.51.100.9", "198.51.100.10", "198.51.100.11"}

// All selectors are locally bound addresses. No VLESS or AWG client is
// simulated here. Unique RPDB slots and SNAT are crossed on the same link.
func pairSelectors(f *fixture) {
	f.plan.Policies = nil
	f.entry.Origins = nil
	f.entry.LocalSources = nil
	f.exit.Claims.AssignedSNAT = nil
	f.exit.Egress.AssignedIPs = nil
	for i, src := range pairSources {
		source := netip.MustParsePrefix(src + "/32")
		snat := netip.MustParseAddr(pairExitAddresses[i])
		offset := uint32(i)
		f.plan.Policies = append(f.plan.Policies, NativeGREPolicy{
			Source: source, SNAT: snat, EntryTable: 261 + offset, EntryPriority: 1601 + offset,
			ExitTable: 361 + offset, ExitPriority: 1701 + offset,
		})
		f.entry.Origins = append(f.entry.Origins, SelectorOrigin{Source: source, Local: true})
		f.entry.LocalSources = append(f.entry.LocalSources, source.Addr())
		f.exit.Claims.AssignedSNAT = append(f.exit.Claims.AssignedSNAT, snat)
		f.exit.Egress.AssignedIPs = append(f.exit.Egress.AssignedIPs, snat)
	}
}

func preparePairSide(t *testing.T, ns uint64, side Side) (func(), func(), func()) {
	ctx := t.Context()
	f := testFixture()
	start, err := time.Parse(time.RFC3339Nano, os.Getenv("ICESLAB_GRE_PAIR_START"))
	if err != nil {
		t.Fatal(err)
	}
	f.plan.IssuedAt, f.plan.ValidUntil = start, start.Add(30*time.Second)
	if pairExpires(t, side) {
		f.plan.ValidUntil = start.Add(pairExpiry)
	}
	pairSelectors(&f)
	local, peer := f.entry, f.exit
	underlay := "pairin"
	if side == ExitSide {
		local, peer = f.exit, f.entry
		underlay = "pairex"
		wan, err := net.InterfaceByName("pairwan")
		if err != nil {
			t.Fatal(err)
		}
		local.Egress.Interface = wan.Index
	}
	link, err := net.InterfaceByName(underlay)
	if err != nil {
		t.Fatal(err)
	}
	// The peer ends of the veth come up independently. Wait for bridge
	// carrier before observing the underlay, without retrying any writes.
	deadline := time.Now().Add(2 * time.Second)
	for link.Flags&net.FlagRunning == 0 {
		if time.Now().After(deadline) {
			t.Fatal("bridge carrier timeout")
		}
		time.Sleep(10 * time.Millisecond)
		link, err = net.InterfaceByIndex(link.Index)
		if err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	local.Namespace, local.ObservedAt, local.Underlay.Interface, local.Underlay.MTU = ns, now, link.Index, link.MTU
	d, err := Compile(f.plan, f.pair, local, peer.Claims, now)
	if err != nil {
		t.Fatal(err)
	}
	fence, backend := pairBackends(t, d.Fence)
	if err := fence.FenceClosed(ctx, d.Fence); err != nil {
		t.Fatal(err)
	}
	index, err := backend.PrepareOwnedLink(ctx, d.Netlink.Owner, d.Netlink.Tunnel)
	if err != nil {
		t.Fatal(err)
	}
	routes, removeRoutes := pairRoutes(t, fence, d.Netlink, index)
	if err := CheckLinuxInventoryOwner(ctx, routes, fence, d, Prepared); err != nil {
		t.Fatal(err)
	}
	checkPairInventoryPartition(t, routes, fence, d, Prepared)
	return func() {
			if err := fence.OpenOwned(ctx, d.Fence); err != nil {
				t.Fatal(err)
			}
			if err := fence.CheckOpen(ctx, d.Fence); err != nil {
				t.Fatal(err)
			}
			if err := CheckLinuxInventoryOwner(ctx, routes, fence, d, Active); err != nil {
				t.Fatal(err)
			}
			checkPairInventoryPartition(t, routes, fence, d, Active)
		}, func() {
			if exitExpiresFirst(t) && side == EntrySide && fence.CheckOpen(ctx, d.Fence) != nil {
				t.Fatal("entry expired before exit probe")
			}
			if pairExpires(t, side) && !errors.Is(fence.CheckOpen(ctx, d.Fence), ErrNativeGREUnready) {
				t.Fatal("expired permit still open")
			}
			if err := fence.CloseOwned(ctx, d.Fence.Owner); err != nil {
				t.Fatal(err)
			}
			if !errors.Is(fence.CheckOpen(ctx, d.Fence), ErrNativeGREUnready) {
				t.Fatal("permit persisted")
			}
			if CheckLinuxInventoryOwner(ctx, routes, fence, d, Active) == nil {
				t.Fatal("closed fence retained ownership proof")
			}
		}, func() {
			removeRoutes()
			if err := backend.RemoveOwnedLink(ctx, d.Netlink.Owner, d.Netlink.Tunnel); err != nil {
				t.Fatal(err)
			}
		}
}

func checkPairInventoryPartition(t *testing.T, routes *LinuxRPDB, fence *LinuxNFTFence, drawing Drawing, phase Phase) {
	owners, err := routes.inventoryClaims(fence.inventoryReceipts())
	if err != nil {
		t.Fatalf("inventory owners at phase %d: %v", phase, err)
	}
	if len(owners) != 1 || owners[0].phase != phase || !reflect.DeepEqual(owners[0].drawing, drawing) {
		t.Fatalf("unexpected inventory owner at phase %d", phase)
	}
	driver, ok := fence.driver.(*LinuxNFTCommand)
	if !ok {
		t.Fatal("pair inventory requires the Linux nft driver")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	parts, spent, err := driver.partitionResources(ctx, owners, fence)
	if err != nil {
		t.Fatalf("inventory partition at phase %d: %v", phase, err)
	}
	if len(parts) != 2 || len(spent) != 0 {
		t.Fatalf("inventory partitions at phase %d: got %d, want 2", phase, len(parts))
	}
	foreign, managed := parts[0], parts[1]
	tunnel := drawing.Netlink.Tunnel
	inner := tunnel.LocalInner.Addr()
	checkPairPartitionValues(t, "GRE tunnel", foreign.Tunnels, managed.Tunnels,
		[]NativeGRETunnelClaim{{LocalOuter: tunnel.LocalOuter, RemoteOuter: tunnel.RemoteOuter, Key: tunnel.Key}})
	checkPairPartitionValues(t, "inner address", foreign.Addresses, managed.Addresses, []netip.Addr{inner})

	prefixes := []netip.Prefix{netip.PrefixFrom(inner, 32)}
	for _, route := range drawing.Netlink.Routes {
		if route.Destination != defaultIPv4 {
			prefixes = append(prefixes, route.Destination)
		}
	}
	checkPairPartitionValues(t, "routes", foreign.Routes, managed.Routes, prefixes)

	tables := make([]uint32, 0, len(drawing.Netlink.Rules))
	priorities := make([]uint32, 0, len(drawing.Netlink.Rules))
	for _, rule := range drawing.Netlink.Rules {
		tables = append(tables, rule.Table)
		priorities = append(priorities, rule.Priority)
	}
	checkPairPartitionValues(t, "tables", foreign.Tables, managed.Tables, tables)
	checkPairPartitionValues(t, "priorities", foreign.Priorities, managed.Priorities, priorities)

	// The staged exit already reserves these SNAT addresses even though its
	// lease and the active translation rules have yet to be installed.
	var snat []netip.Addr
	if drawing.Fence.Side == ExitSide {
		for _, policy := range drawing.Fence.Policies {
			snat = append(snat, policy.SNAT)
		}
	}
	checkPairPartitionValues(t, "SNAT reservations", foreign.SNAT, managed.SNAT, snat)
	if len(managed.AssignedSNAT) != 0 {
		t.Fatal("managed inventory contains eligible SNAT addresses")
	}
}

func checkPairPartitionValues[T comparable](t *testing.T, kind string, foreign, managed, want []T) {
	t.Helper()
	if len(managed) != len(want) {
		t.Fatalf("managed %s: got %v, want %v", kind, managed, want)
	}
	for _, value := range want {
		if !slices.Contains(managed, value) || slices.Contains(foreign, value) {
			t.Fatalf("expected %s %v only in the managed partition", kind, value)
		}
	}
}
func pairBackends(t *testing.T, plan FencePlan) (*LinuxNFTFence, *LinuxGRELink) {
	owner := plan.Owner
	endpoint := Endpoint{Namespace: owner.Namespace, NodeID: owner.NodeID, Generation: owner.Generation}
	id := JournalIdentity{StoreID: testID(90), NodeID: owner.NodeID, Namespace: owner.Namespace}
	verifier, err := NewLinuxOwnedGRETunnel(endpoint, id)
	if err != nil {
		t.Fatal(err)
	}
	driver, err := namespaceNFTCommand(owner.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	fence, err := NewLinuxNFTFence(endpoint, id, driver, verifier)
	if err != nil {
		t.Fatal(err)
	}
	// Each namespace has one synchronous writer for the entire test.
	backend, err := NewLinuxGRELink(endpoint, id, func(ctx context.Context, e Endpoint, j JournalIdentity, o Owner, tun Tunnel, action GRELinkAction) (func(), error) {
		snap, err := fence.lookup(ctx, owner.Slot)
		state := nftStaged
		if action == GRERemoveLink {
			state = nftSpent
		}
		if err != nil || e != endpoint || j != id || o != owner || tun != plan.Tunnel || snap.handle == 0 || snap.lease || snap.capsule.State != state || snap.capsule.Plan.Owner != owner {
			return nil, ErrNativeGREConflict
		}
		return func() {}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return fence, backend
}

// Only this test writes policy tables in its fresh, isolated namespace.
// The priority range is empty and no higher-priority override is installed.
func pairRoutes(t *testing.T, fence *LinuxNFTFence, plan NetlinkPlan, index int) (*LinuxRPDB, func()) {
	ctx := t.Context()
	owner := plan.Owner
	endpoint := Endpoint{Namespace: owner.Namespace, NodeID: owner.NodeID, Generation: owner.Generation}
	id := JournalIdentity{StoreID: testID(90), NodeID: owner.NodeID, Namespace: owner.Namespace}
	if len(plan.Rules) != len(pairSources) || len(plan.Routes) != 2*len(plan.Rules) {
		t.Fatal("incomplete kernel pair plan")
	}
	authority := func(ctx context.Context, e Endpoint, j JournalIdentity, want NetlinkPlan, got int, action RPDBAction) (func(), error) {
		if e != endpoint || j != id || got != index || !reflect.DeepEqual(want, plan) {
			return nil, ErrNativeGREConflict
		}
		snap, err := fence.lookup(ctx, owner.Slot)
		state := nftStaged
		if action == RPDBRemove {
			state = nftSpent
		} else if action == RPDBCheck && snap.capsule.State == nftOpened {
			state = nftOpened
		}
		if err != nil || snap.handle == 0 || snap.lease != (state == nftOpened) || snap.capsule.State != state || snap.capsule.Plan.Owner != owner || snap.capsule.Plan.Tunnel != plan.Tunnel {
			return nil, ErrNativeGREConflict
		}
		return func() {}, nil
	}
	routes, err := NewLinuxRPDB(endpoint, id, authority)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := routes.PrepareOwnedRoutes(ctx, plan, index); err != nil {
			t.Fatalf("prepare RPDB: %v", err)
		}
		if err := routes.CheckOwnedRoutes(ctx, plan, index); err != nil {
			t.Fatalf("verify RPDB: %v", err)
		}
	}
	return routes, func() {
		// Neither the tag nor the exact same plan proves ownership to a new writer.
		restarted, err := NewLinuxRPDB(endpoint, id, authority)
		if err != nil {
			t.Fatal(err)
		}
		if !errors.Is(restarted.RemoveOwnedRoutes(ctx, plan, index), ErrNativeGREConflict) {
			t.Fatal("writer without receipts could remove live routes")
		}
		for range 2 {
			if err := routes.RemoveOwnedRoutes(ctx, plan, index); err != nil {
				t.Fatalf("remove RPDB: %v", err)
			}
		}
	}
}
