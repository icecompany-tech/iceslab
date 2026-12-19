package chain

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// GRELeaseGate is a dialer for a process-local GRE leg. Its sockets belong to
// the agent process and cannot survive its exit or outlive the lease.
type GRELeaseGate struct {
	mu      sync.Mutex
	current *greSocketLease
	dial    func(context.Context, GREPath, string, netip.AddrPort) (net.Conn, error)
}

type greSocketLease struct {
	path     GREPath
	deadline time.Time
	context  context.Context
	cancel   context.CancelFunc
	conns    map[*greLeaseConn]struct{}
}

func NewGRELeaseGate() *GRELeaseGate { return &GRELeaseGate{dial: dialBoundGRE} }

func (g *GRELeaseGate) SelectGRE(ctx context.Context, path GREPath, deadline time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	slotText, prefix := strings.CutPrefix(path.Interface, "gre-l")
	slot, parseErr := strconv.Atoi(slotText)
	if !prefix || parseErr != nil || strconv.Itoa(slot) != slotText || slot < 1 || slot > 4095 || path.Table != 100000+slot ||
		!path.Local.Is4() || !path.Peer.Is4() ||
		!path.Local.IsPrivate() || !path.Peer.IsPrivate() || path.Local == path.Peer {
		return ErrGREInvalid
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !time.Now().Before(deadline) {
		g.closeLocked()
		return ErrGREUnverified
	}
	if g.current != nil && g.current.path == path && !deadline.Before(g.current.deadline) {
		return nil // A duplicate cannot extend an existing lease.
	}
	g.closeLocked()
	leaseCtx, cancel := context.WithDeadline(context.Background(), deadline)
	lease := &greSocketLease{path: path, deadline: deadline, context: leaseCtx, cancel: cancel, conns: make(map[*greLeaseConn]struct{})}
	g.current = lease
	context.AfterFunc(leaseCtx, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.current == lease {
			g.closeLocked()
		}
	})
	return nil
}

func (g *GRELeaseGate) BlockGRE(context.Context) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.closeLocked()
	return nil
}

func (g *GRELeaseGate) closeLocked() {
	lease := g.current
	g.current = nil
	if lease != nil {
		lease.cancel()
		for c := range lease.conns {
			_ = c.conn.Close()
		}
		clear(lease.conns)
	}
}

// DialContext accepts only a literal port on the selected inner IPv4 peer.
// It always binds both the source address and the GRE interface.
func (g *GRELeaseGate) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	peer, err := netip.ParseAddrPort(address)
	if err != nil || peer.Port() == 0 || (network != "tcp4" && network != "udp4") {
		return nil, ErrGREInvalid
	}
	g.mu.Lock()
	lease := g.current
	if lease == nil || lease.path.Peer != peer.Addr() || !time.Now().Before(lease.deadline) {
		g.mu.Unlock()
		return nil, ErrGREUnverified
	}
	g.mu.Unlock()

	dialCtx, cancel := context.WithDeadline(ctx, lease.deadline)
	defer cancel()
	stop := context.AfterFunc(lease.context, cancel)
	defer stop()
	conn, err := g.dial(dialCtx, lease.path, network, peer)
	if err != nil {
		return nil, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.current != lease || dialCtx.Err() != nil || !time.Now().Before(lease.deadline) {
		_ = conn.Close()
		return nil, ErrGREUnverified
	}
	if err := conn.SetDeadline(lease.deadline); err != nil {
		_ = conn.Close()
		return nil, err
	}
	c := &greLeaseConn{conn: conn, gate: g, lease: lease}
	lease.conns[c] = struct{}{}
	return c, nil
}

func dialBoundGRE(ctx context.Context, path GREPath, network string, peer netip.AddrPort) (net.Conn, error) {
	var local net.Addr = &net.TCPAddr{IP: path.Local.AsSlice()}
	if network == "udp4" {
		local = &net.UDPAddr{IP: path.Local.AsSlice()}
	}
	dialer := net.Dialer{LocalAddr: local, Control: func(_, _ string, c syscall.RawConn) error {
		var bindErr error
		if err := c.Control(func(fd uintptr) {
			bindErr = syscall.SetsockoptString(int(fd), syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE, path.Interface)
		}); err != nil {
			return err
		}
		if bindErr != nil {
			return fmt.Errorf("bind GRE interface: %w", bindErr)
		}
		return nil
	}}
	return dialer.DialContext(ctx, network, peer.String())
}

type greLeaseConn struct {
	conn  net.Conn
	gate  *GRELeaseGate
	lease *greSocketLease
}

func (c *greLeaseConn) Read(p []byte) (int, error)  { return c.conn.Read(p) }
func (c *greLeaseConn) Write(p []byte) (int, error) { return c.conn.Write(p) }
func (c *greLeaseConn) LocalAddr() net.Addr         { return c.conn.LocalAddr() }
func (c *greLeaseConn) RemoteAddr() net.Addr        { return c.conn.RemoteAddr() }

func (c *greLeaseConn) Close() error {
	c.gate.mu.Lock()
	delete(c.lease.conns, c)
	c.gate.mu.Unlock()
	return c.conn.Close()
}

func (c *greLeaseConn) capDeadline(t time.Time) time.Time {
	if t.IsZero() || t.After(c.lease.deadline) {
		return c.lease.deadline
	}
	return t
}

func (c *greLeaseConn) SetDeadline(t time.Time) error { return c.conn.SetDeadline(c.capDeadline(t)) }
func (c *greLeaseConn) SetReadDeadline(t time.Time) error {
	return c.conn.SetReadDeadline(c.capDeadline(t))
}
func (c *greLeaseConn) SetWriteDeadline(t time.Time) error {
	return c.conn.SetWriteDeadline(c.capDeadline(t))
}
