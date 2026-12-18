package chain

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Run only on a disposable Linux runner, inside sudo unshare --net.
func TestGREKernelNamespace(t *testing.T) {
	if os.Getenv("ICESLAB_GRE_KERNEL_NS_TEST") != "1" {
		t.Skip("requires opt-in and an isolated disposable Linux network namespace")
	}
	for _, binary := range []string{"nft", "ip", "ping", "unshare"} {
		if _, err := exec.LookPath(binary); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	ownNS := greNamespaceCheck(t, ctx, false)
	peer := exec.CommandContext(ctx, "unshare", "--net", "--", os.Args[0], "-test.run=^TestGREKernelNamespacePeer$")
	peer.Env = append(os.Environ(), "ICESLAB_GRE_KERNEL_NS_PEER=1", "ICESLAB_GRE_TEST_NS="+ownNS)
	peer.Stderr = os.Stderr
	peer.Stdout = os.Stderr
	stdin, err := peer.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	signals, signalWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer signals.Close()
	defer signalWriter.Close()
	peer.ExtraFiles = []*os.File{signalWriter}
	if err := peer.Start(); err != nil {
		t.Fatal(err)
	}
	_ = signalWriter.Close()
	t.Cleanup(func() { _ = stdin.Close(); _ = peer.Process.Kill(); _ = peer.Wait() })
	scanner := bufio.NewScanner(signals)
	readSignal := func(want string) {
		t.Helper()
		if !scanner.Scan() || scanner.Text() != want {
			t.Fatalf("peer did not report %q: %q (%v)", want, scanner.Text(), scanner.Err())
		}
	}
	readSignal("namespace")
	peerNS, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/net", peer.Process.Pid))
	if err != nil || !greNamespaceID.MatchString(peerNS) || peerNS == ownNS || peerNS == os.Getenv("ICESLAB_GRE_PARENT_NS") {
		t.Fatalf("peer network namespace is not isolated: %v", err)
	}
	greNamespaceIP(t, ctx, "link", "add", "gred0", "type", "veth", "peer", "name", "gred1")
	greNamespaceIP(t, ctx, "link", "set", "gred1", "netns", strconv.Itoa(peer.Process.Pid))
	greNamespaceIP(t, ctx, "link", "set", "lo", "up")
	greNamespaceIP(t, ctx, "address", "add", "198.18.0.1/30", "dev", "gred0")
	greNamespaceIP(t, ctx, "link", "set", "gred0", "up")
	if _, err := fmt.Fprintln(stdin, "configure"); err != nil {
		t.Fatal(err)
	}
	readSignal("ready")
	m, err := NewGREManager(GREConfig{Slot: 3, StatePath: filepath.Join(t.TempDir(), "intent.json")})
	if err != nil {
		t.Fatal(err)
	}
	spec := GRESpec{LinkID: uuid.New(), OuterLocal: netip.MustParseAddr("198.18.0.1"), OuterPeer: netip.MustParseAddr("198.18.0.2"),
		InnerLocal: netip.MustParseAddr("172.23.197.1"), InnerPeer: netip.MustParseAddr("172.23.197.2"), MTU: 1400}
	gate, err := NewGREKernelGate(m, spec)
	if err != nil {
		t.Fatal(err)
	}
	path, err := m.prepare(ctx, 1, spec, gate)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.ProbeBound(ctx, spec.LinkID, 1); err != nil {
		t.Fatal(err)
	}
	dial := func(local, remote netip.Addr, lifetime time.Duration) (net.Conn, error) {
		d := net.Dialer{Timeout: lifetime, LocalAddr: &net.TCPAddr{IP: local.AsSlice()}}
		return d.DialContext(ctx, "tcp4", netip.AddrPortFrom(remote, 39091).String())
	}
	requireClosed := func() {
		t.Helper()
		if c, err := dial(path.Local, path.Peer, 400*time.Millisecond); err == nil {
			_ = c.Close()
			t.Fatal("new GRE TCP connection escaped closed fence")
		}
	}
	echo := func(c net.Conn) error {
		if err := c.SetDeadline(time.Now().Add(time.Second)); err != nil {
			return err
		}
		if _, err := c.Write([]byte{'x'}); err != nil {
			return err
		}
		var b [1]byte
		if _, err := io.ReadFull(c, b[:]); err != nil {
			return err
		}
		if b[0] != 'x' {
			return fmt.Errorf("unexpected echo byte")
		}
		return nil
	}
	requireClosed()
	direct, err := dial(spec.OuterLocal, spec.OuterPeer, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer direct.Close()
	deadline := time.Now().Truncate(time.Second).Add(5 * time.Second)
	if err := gate.SelectGRE(ctx, path, deadline); err != nil {
		t.Fatal(err)
	}
	gre, err := dial(path.Local, path.Peer, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer gre.Close()
	if err := echo(gre); err != nil {
		t.Fatal(err)
	}
	peerSends := func() {
		t.Helper()
		if _, err := fmt.Fprintln(stdin, "send"); err != nil {
			t.Fatal(err)
		}
		readSignal("sent")
	}
	peerSends()
	var inbound [1]byte
	if _, err := io.ReadFull(gre, inbound[:]); err != nil || inbound[0] != 'y' {
		t.Fatalf("peer-initiated GRE data before expiry: %q %v", inbound, err)
	}
	// No agent callback or BlockGRE runs at the deadline; the nft child has exited.
	time.Sleep(time.Until(deadline.Add(100 * time.Millisecond)))
	peerSends()
	if err := gre.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(gre, inbound[:]); !os.IsTimeout(err) {
		t.Fatalf("expected established GRE input to time out: %v", err)
	}
	if err := echo(gre); err == nil {
		t.Fatal("established GRE flow survived kernel deadline")
	}
	requireClosed()
	if err := echo(direct); err != nil {
		t.Fatalf("neighboring direct flow: %v", err)
	}
}

func TestGREKernelNamespacePeer(t *testing.T) {
	if os.Getenv("ICESLAB_GRE_KERNEL_NS_TEST") != "1" || os.Getenv("ICESLAB_GRE_KERNEL_NS_PEER") != "1" {
		t.Skip("helper only")
	}
	ctx := t.Context()
	greNamespaceCheck(t, ctx, true)
	signals := os.NewFile(3, "GRE test signals")
	defer signals.Close()
	signal := func(word string) {
		if _, err := fmt.Fprintln(signals, word); err != nil {
			t.Fatal(err)
		}
	}
	signal("namespace")
	stdin := bufio.NewScanner(os.Stdin)
	if !stdin.Scan() || stdin.Text() != "configure" {
		t.Fatal("parent did not configure peer")
	}
	greNamespaceIP(t, ctx, "link", "set", "lo", "up")
	greNamespaceIP(t, ctx, "address", "add", "198.18.0.2/30", "dev", "gred1")
	greNamespaceIP(t, ctx, "link", "set", "gred1", "up")
	greNamespaceIP(t, ctx, "tunnel", "add", "gre-l3", "mode", "gre", "local", "198.18.0.2", "remote", "198.18.0.1", "dev", "gred1")
	greNamespaceIP(t, ctx, "address", "add", "172.23.197.2/32", "dev", "gre-l3")
	greNamespaceIP(t, ctx, "link", "set", "gre-l3", "mtu", "1400", "up")
	greNamespaceIP(t, ctx, "route", "add", "172.23.197.1/32", "dev", "gre-l3")
	l, err := net.Listen("tcp4", "0.0.0.0:39091")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	signal("ready")
	greConn := make(chan net.Conn, 1)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			if c.RemoteAddr().(*net.TCPAddr).IP.Equal(net.IPv4(172, 23, 197, 1)) {
				select {
				case greConn <- c:
				default:
				}
			}
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	var selected net.Conn
	for stdin.Scan() {
		if stdin.Text() != "send" {
			t.Fatal("unexpected peer command")
		}
		if selected == nil {
			select {
			case selected = <-greConn:
			case <-time.After(time.Second):
				t.Fatal("peer has no established GRE session")
			}
		}
		if _, err := selected.Write([]byte{'y'}); err != nil {
			t.Fatal(err)
		}
		signal("sent")
	}
}

var greNamespaceID = regexp.MustCompile(`^net:\[[1-9][0-9]*\]$`)

func greNamespaceCheck(t *testing.T, ctx context.Context, peer bool) string {
	t.Helper()
	own, err := os.Readlink("/proc/self/ns/net")
	init, initErr := os.Readlink("/proc/1/ns/net")
	parent := os.Getenv("ICESLAB_GRE_PARENT_NS")
	if err != nil || initErr != nil || !greNamespaceID.MatchString(parent) || !greNamespaceID.MatchString(own) || own == init || own == parent {
		t.Fatal("GRE integration requires a separate network namespace")
	}
	if peer {
		testNS := os.Getenv("ICESLAB_GRE_TEST_NS")
		if !greNamespaceID.MatchString(testNS) || testNS == parent || testNS == own {
			t.Fatal("GRE peer requires a third network namespace")
		}
	}
	links, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range links {
		switch link.Name {
		case "lo":
			continue
		case "gre0", "gretap0", "erspan0", "ip6gre0", "tunl0", "sit0", "ip6tnl0":
			addrs, err := link.Addrs()
			if err == nil && len(addrs) == 0 && link.Flags&net.FlagUp == 0 {
				continue
			}
		}
		t.Fatalf("unexpected interface in the test network namespace: %s", link.Name)
	}
	for _, family := range []string{"-4", "-6"} {
		out, err := exec.CommandContext(ctx, "ip", "-j", family, "route", "show", "table", "all").Output()
		var routes []struct{ Dst string }
		if err != nil || json.Unmarshal(out, &routes) != nil {
			t.Fatalf("cannot verify %s routes: %v", family, err)
		}
		for _, route := range routes {
			if route.Dst == "" || route.Dst == "default" || route.Dst == "0.0.0.0/0" || route.Dst == "::/0" {
				t.Fatalf("unexpected %s default route in GRE test namespace", family)
			}
		}
	}
	return own
}

func greNamespaceIP(t *testing.T, ctx context.Context, args ...string) {
	t.Helper()
	if output, err := exec.CommandContext(ctx, "ip", args...).CombinedOutput(); err != nil {
		t.Fatalf("ip %v: %v (%s)", args, err, output)
	}
}
