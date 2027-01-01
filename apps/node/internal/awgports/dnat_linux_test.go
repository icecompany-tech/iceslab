package awgports

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestAWGPortDNATPlan(t *testing.T) {
	now := time.Now().UTC()
	p := preparePortFixture(2, now)
	p.Reservation.First, p.Reservation.Last, p.Reservation.PeerFirst = 65534, 65535, 65534
	instance := uuid.New()
	got, err := dnatBatch(p, instance, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"create table ip ", "65534 : 10.77.0.2 . 65534", "65535 : 10.77.0.2 . 65535", "ct original ip daddr 192.0.2.10", "ct direction original", "ct direction reply", "ct status dnat", "meta time <", "flags timeout", "counter drop"} {
		if !strings.Contains(got, s) {
			t.Fatal("missing DNAT term", s)
		}
	}
	if strings.Contains(got, "add element ip "+dnatTable(p)+" permit") {
		t.Fatal("preparation opened a port")
	}
	if again, err := dnatBatch(p, instance, now); err != nil || again != got {
		t.Fatal("non-deterministic plan")
	}
	if plan, err := dnatBatch(p, uuid.Nil, now); err == nil || plan != "" {
		t.Fatal("missing holder accepted")
	}
	other, err := dnatBatch(p, uuid.New(), now)
	if err != nil || strings.Contains(other, permitSet(instance)) {
		t.Fatal("holder identity reused")
	}
	next := p
	next.Reservation.Ref.Version++
	if dnatTable(next) == dnatTable(p) {
		t.Fatal("reservation versions overlap")
	}
	for i := range 8 {
		bad := p
		switch i {
		case 0:
			bad.Reservation.PeerFirst++
		case 1:
			bad.Reservation.Transport = "udp; drop"
		case 2:
			bad.RouteUntil = now
		case 3:
			bad.Reservation.LeaseUntil = now
		case 4:
			bad.Uplink = bad.TunnelIndex
		case 5:
			bad.Reservation.LocalIP = bad.Reservation.PeerIP
		case 6:
			bad.Reservation.Ref.Version = 0
		case 7:
			bad.Reservation.Ref.ID = [16]byte{}
		}
		if batch, err := dnatBatch(bad, instance, now); err == nil || batch != "" {
			t.Fatal("unsafe DNAT plan", i)
		}
	}
	if batch, err := (&PortClaim{}).dnat(context.Background()); err == nil || batch != "" {
		t.Fatal("unowned publication")
	}
}

// The isolated router owns nft execution. This helper only holds actual
// sockets and emits plans after verifying the namespace and the claim.
func TestAWGPortDNATIsolated(t *testing.T) {
	if os.Getenv("ICESLAB_AWGPORTS_DNAT_SMOKE") != "1" {
		t.Skip("requires isolated DNAT lab")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ns := requireAWGPortUserNetwork(t)
	index := func(name string) int {
		iface, err := net.InterfaceByName(name)
		if err != nil || iface.Flags&net.FlagUp == 0 {
			t.Fatal("missing lab interface")
		}
		return iface.Index
	}
	links, err := net.Interfaces()
	if err != nil || len(links) != 6 {
		t.Fatal("unexpected topology")
	}
	for _, name := range []string{"lo", "rsa0", "rsb0", "br0", "roa0", "rob0"} {
		index(name)
	}
	input := bufio.NewScanner(os.Stdin)
	phase := func(s string) {
		if !input.Scan() || input.Text() != s {
			t.Fatal("unexpected lab stage")
		}
	}
	if mode := os.Getenv("ICESLAB_DNAT_MODE"); mode == "recover" || mode == "restart" || mode == "handover" {
		checkDNATRecovery(t, ns, index, phase)
		return
	}
	if os.Getenv("ICESLAB_DNAT_MODE") == "reuse" {
		checkDNATReuse(t, ns, index, phase)
		return
	}
	var claims []*PortClaim
	defer func() {
		for _, c := range claims {
			_ = c.Close()
		}
	}()
	encode := func(batch string, err error) string {
		t.Helper()
		if err != nil || batch == "" {
			t.Fatal("DNAT transaction", err)
		}
		return base64.StdEncoding.EncodeToString([]byte(batch))
	}
	// Delay commands for an old peer on B's public IP and port. All four
	// reservations are cancelled before any traffic is allowed. Reuse the
	// socket only after the isolated router confirms its disabled state.
	for _, installed := range []bool{false, true} {
		for _, transport := range []string{"tcp", "udp"} {
			p := preparePortFixture(ns, time.Now().UTC())
			p.UplinkName = "br0"
			p.Uplink = index("br0")
			p.TunnelIndex = index("rsa0")
			p.SNAT = netip.MustParseAddr("198.51.100.12")
			p.Reservation.LocalIP = p.SNAT
			p.Reservation.Transport = transport
			p.Reservation.First, p.Reservation.Last, p.Reservation.PeerFirst = 24011, 24011, 31011
			c, err := ClaimAWGPort(t.Context(), p.Reservation.Ref, func(context.Context, ReservationRef) (ExitObservation, error) { return p, nil })
			if err != nil {
				t.Fatal("prior claim", err)
			}
			if s, err := c.armDNAT(t.Context()); err == nil || s != "" {
				t.Fatal("activation without staging")
			}
			copyBeforeStage := *c
			plan := encode(c.dnat(t.Context()))
			if s, err := copyBeforeStage.dnat(t.Context()); err == nil || s != "" {
				t.Fatal("second stage")
			}
			var cancel string
			if installed {
				cancel = encode(c.cancelPreparedDNAT())
			} else {
				cancel = encode(c.cancelUninstalledDNAT())
			}
			fmt.Println("PRIOR", dnatTable(p), p.RouteUntil.Unix(), plan, encode(c.armDNAT(t.Context())), cancel)
			phase("invalidate")
			// The panel no longer confirms the staged route. Even if its old
			// observation recurs, no new grant may be issued. Keep the socket
			// until the router has verified cancellation of the earlier batch.
			if installed {
				p.Reservation.LeaseVersion++
			} else {
				p.RouteRevision++
			}
			if arm, err := c.armDNAT(t.Context()); err == nil || arm != "" {
				t.Fatal("stale authority armed")
			}
			if installed {
				p.Reservation.LeaseVersion--
			} else {
				p.RouteRevision--
			}
			if arm, err := c.armDNAT(t.Context()); err == nil || arm != "" {
				t.Fatal("stale authority revived")
			}
			if s, err := copyBeforeStage.armDNAT(t.Context()); err == nil || s != "" {
				t.Fatal("stale copy revived")
			}
			if portDescriptors.Load() != 1 {
				t.Fatal("socket released before cancellation")
			}
			if other, err := ClaimAWGPort(t.Context(), p.Reservation.Ref, func(context.Context, ReservationRef) (ExitObservation, error) { return p, nil }); other != nil || !errors.Is(err, ErrPortConflict) {
				t.Fatal("port reused before cancellation")
			}
			fmt.Println("BLOCKED")
			phase("retired")
			if err := c.Close(); err != nil {
				t.Fatal("prior release")
			}
			if s, err := c.armDNAT(t.Context()); err == nil || s != "" {
				t.Fatal("rearm after release")
			}
		}
	}
	parentA, cancelA := context.WithCancel(t.Context())
	defer cancelA()
	now := time.Now().UTC()
	for i := range 2 {
		for _, transport := range []string{"tcp", "udp"} {
			p := preparePortFixture(ns, now)
			p.Reservation.Transport = transport
			p.UplinkName = "br0"
			p.Uplink = index("br0")
			p.TunnelIndex = index([]string{"rsa0", "rsb0"}[i])
			p.SNAT = netip.MustParseAddr([]string{"198.51.100.11", "198.51.100.12"}[i])
			p.Reservation.LocalIP = p.SNAT
			p.Reservation.PeerIP = netip.MustParseAddr([]string{"10.77.0.2", "10.77.0.6"}[i])
			p.PeerSelector = netip.PrefixFrom(p.Reservation.PeerIP, 32)
			p.Reservation.First, p.Reservation.Last, p.Reservation.PeerFirst = 24011, 24012-uint16(i), 31011+1000*uint16(i)
			if i == 1 {
				p.RouteUntil = now.Truncate(time.Second).Add(12 * time.Second)
			}
			parent := t.Context()
			if i == 0 {
				parent = parentA
			}
			c, err := ClaimAWGPort(parent, p.Reservation.Ref, func(context.Context, ReservationRef) (ExitObservation, error) { return p, nil })
			if err != nil {
				t.Fatal("claim", err)
			}
			claims = append(claims, c)
			batch, err := c.dnat(t.Context())
			if err != nil {
				t.Fatal("plan", err)
			}
			fmt.Println("PLAN", dnatTable(p), p.RouteUntil.Unix(), base64.StdEncoding.EncodeToString([]byte(batch)))
		}
	}
	phase("prepared")
	for _, c := range claims {
		foreign := *c
		foreign.instance = uuid.New()
		fmt.Println("ARM", encode(c.armDNAT(t.Context())), encode(c.cancelPreparedDNAT()), encode(foreign.armDNAT(t.Context())), encode(foreign.closeDNAT()))
	}
	phase("cancel")
	cancelA()
	for _, c := range claims[:2] {
		if s, err := c.armDNAT(t.Context()); err == nil || s != "" {
			t.Fatal("cancelled activation")
		}
		fmt.Println("CLOSE", encode(c.closeDNAT()))
	}
	// The router still has live permits at this barrier. Cancellation of
	// the caller must not allow another listener to take either port.
	phase("before-close")
	checkHeld := func(c *PortClaim) {
		t.Helper()
		select {
		case <-c.Done():
			t.Fatal("released before confirmed cleanup")
		default:
		}
		if other, err := ClaimAWGPort(t.Context(), c.proof.Reservation.Ref, c.observe); other != nil || !errors.Is(err, ErrPortConflict) {
			t.Fatal("rebound during withdrawal")
		}
	}
	for _, c := range claims[:2] {
		checkHeld(c)
	}
	fmt.Println("PINNED")
	phase("closed")
	for i, c := range claims {
		if i < 2 {
			checkHeld(c)
			continue
		}
		if _, err := c.Check(t.Context()); err != nil {
			t.Fatal("claim lost before cleanup", i)
		}
	}
	fmt.Println("HELD")
	phase("expired")
	for i, c := range claims {
		if i < 2 {
			checkHeld(c)
		} else {
			select {
			case <-c.Done():
			case <-time.After(time.Second):
				t.Fatal("B expiry")
			}
			if batch, err := c.dnat(t.Context()); err == nil || batch != "" {
				t.Fatal("stale plan")
			}
			if arm, err := c.armDNAT(t.Context()); err == nil || arm != "" {
				t.Fatal("expired activation")
			}
			if closeBatch, err := c.closeDNAT(); err != nil || closeBatch == "" {
				t.Fatal("expiry prevents withdrawal")
			}
		}
		if c.Close() != nil {
			t.Fatal("close")
		}
	}
	if portDescriptors.Load() != 0 {
		t.Fatal("descriptor leak")
	}
}
