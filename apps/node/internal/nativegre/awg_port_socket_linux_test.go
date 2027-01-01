package nativegre

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/awgports"
)

// Linux supplies the uplink, addresses, INET_DIAG and exclusive binds.
// GRE ownership, route tables and the tunnel permit remain fixture data.
func TestAWGPortSocketNamespace(t *testing.T) {
	if os.Getenv("ICESLAB_GRE_PORT_CLAIM") != "1" {
		t.Skip("requires isolated port claim runner")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for _, part := range []string{"user", "net"} {
		current, e := os.Readlink("/proc/thread-self/ns/" + part)
		parent := os.Getenv("parent_" + part)
		if e != nil || parent == "" || current == parent || os.Geteuid() != 0 {
			t.Fatal("unsafe namespace")
		}
	}
	ns, e := os.Stat("/proc/thread-self/ns/net")
	if e != nil {
		t.Fatal(e)
	}
	links, e := net.Interfaces()
	if e != nil || len(links) != 3 {
		t.Fatal("unexpected interfaces")
	}
	for _, name := range []string{"lo", "portwan", "portpeer"} {
		if link, e := net.InterfaceByName(name); e != nil || link.Flags&net.FlagUp == 0 {
			t.Fatal("missing isolated link")
		}
	}
	wan, _ := net.InterfaceByName("portwan")
	now := time.Now().UTC().Truncate(time.Second)
	plan := portInstallFixture(now)
	plan.exit.Namespace = ns.Sys().(*syscall.Stat_t).Ino
	plan.exit.Egress.Interface = wan.Index
	f := newAWGPortObservationFixture(t, awgPortFixtureOptions{phase: Active}, plan, true)
	h := newTestControl(t, &plan, ExitSide)
	ctrl, e := NewControl(f.runtime.Executor, h.control.inspect, h.kernel)
	if e != nil {
		t.Fatal(e)
	}
	ctrl.executor.netlink.(*LinuxNetlink).path = &pathFixture{observed: plan.exit}

	udp := AWGPortGrant{Reservation: f.reservation, Installation: testID(87), Fence: h.fence}
	tcp := udp
	tcp.Installation = testID(88)
	tcp.Reservation.Ref.ID = testID(89)
	tcp.Reservation.Transport = "tcp"
	grants := map[awgports.ReservationRef]AWGPortGrant{udp.Reservation.Ref: udp, tcp.Reservation.Ref: tcp}
	reads := map[awgports.ReservationRef]int{}
	lookup := func(ctx context.Context, ref awgports.ReservationRef) (AWGPortGrant, error) {
		reads[ref]++
		g, ok := grants[ref]
		if !ok {
			return AWGPortGrant{}, ErrNativeGREUnready
		}
		return g, ctx.Err()
	}
	claim, e := f.runtime.PortInstaller(ctrl, lookup)
	if e != nil {
		t.Fatal(e)
	}
	// No wildcard or reusable bind. A failed bind is evidence of exclusion
	// only for EADDRINUSE on the same address, port and protocol.
	bind := func(g AWGPortGrant, busy bool) {
		t.Helper()
		r := g.Reservation
		typ := syscall.SOCK_DGRAM
		if r.Transport == "tcp" {
			typ = syscall.SOCK_STREAM
		}
		fd, err := syscall.Socket(syscall.AF_INET, typ|syscall.SOCK_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer syscall.Close(fd)
		err = syscall.Bind(fd, &syscall.SockaddrInet4{Addr: r.LocalIP.As4(), Port: int(r.First)})
		if busy && !errors.Is(err, syscall.EADDRINUSE) || !busy && err != nil {
			t.Fatalf("unexpected %s bind busy=%t: %v", r.Transport, busy, err)
		}
	}
	hold := func(g AWGPortGrant) *awgports.PortClaim {
		t.Helper()
		bind(g, false)
		q := portGrantCommand(g)
		c, e := claim(t.Context(), q)
		if e != nil || c == nil {
			t.Fatalf("port claim refused: %v", e)
		}
		t.Cleanup(func() { _ = c.Close() })
		if reads[g.Reservation.Ref] != 2 {
			t.Fatal("missing lookup around bind")
		}
		bind(g, true)
		got, e := c.Check(t.Context())
		if e != nil || got.Uplink != wan.Index || got.UplinkName != "portwan" || got.Reservation != g.Reservation || reads[g.Reservation.Ref] != 3 {
			t.Fatal("claim did not revalidate the assigned socket")
		}
		return c
	}
	a, b := hold(tcp), hold(udp)
	changed := tcp
	changed.Installation = testID(90)
	grants[tcp.Reservation.Ref] = changed
	if _, err := a.Check(t.Context()); err == nil {
		t.Fatal("replaced installation survived")
	}
	bind(tcp, false)
	grants[tcp.Reservation.Ref] = tcp
	if _, err := a.Check(t.Context()); err == nil {
		t.Fatal("retired claim resurrected")
	}
	if _, err := b.Check(t.Context()); err != nil {
		t.Fatal("TCP retirement affected UDP")
	}
	bind(udp, true)
	f.changeTable(func(table *nftFakeTable) { table.lease = false })
	if _, err := b.Check(t.Context()); err == nil {
		t.Fatal("lost route remained authorized")
	}
	bind(udp, false)
	if next, err := claim(t.Context(), portGrantCommand(udp)); err == nil || next != nil {
		t.Fatal("closed route reissued a claim")
	}
	bind(udp, false)
}

func portGrantCommand(g AWGPortGrant) awgports.InstallCommand {
	r, f := g.Reservation, g.Fence
	q := awgports.InstallCommand{
		Node: f.NodeID, Generation: f.Generation, Installation: g.Installation, Reservation: r.Ref.ID, Version: r.Ref.Version,
		Device: r.DeviceID, Lease: r.LeaseID, LeaseVersion: r.LeaseVersion, Local: r.LocalIP, Peer: r.PeerIP,
		Transport: r.Transport, First: r.First, Last: r.Last, PeerFirst: r.PeerFirst,
		Link: f.LinkID, Attempt: f.AttemptID, Revision: 1, Plan: f.PlanSHA256, Until: f.ValidUntil.Unix(), Nonce: testID(85),
	}
	q.Scope = fmt.Sprintf("%x", q.Mapping())
	return q
}
