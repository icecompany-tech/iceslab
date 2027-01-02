package xray

import (
	"context"
	"io"
	"net"
	"strings"
	"sync"
	"time"
)

// Xray replaces routing rules for new connections only. Keep both halves
// of an already established VLESS stream under the same grant, including
// the datagrams of an existing UDP association. Only Xray handles framing.
type profileTCP struct {
	listener *net.TCPListener
	owner    string
	mu       sync.Mutex
	current  *profileSession
	cancel   context.CancelFunc
	done     sync.WaitGroup
}

type profileSession struct {
	ctx       context.Context
	cancel    context.CancelFunc
	id, scope string
	done      sync.WaitGroup
}

// A versioned RemoveUser may precede the replacement drawing (the
// 503 path). Do not wait for its retry to retire already accepted streams.
func (p *profileTCP) bind(u xrayClient) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if prev := p.current; prev != nil {
		if prev.id == u.ID && prev.scope == u.Inbounds && p.owner == u.Email {
			return
		}
		p.current = nil
		prev.cancel()
		prev.done.Wait()
	}
	if u.ID != "" && u.Email == p.owner {
		ctx, cancel := context.WithCancel(context.Background())
		p.current = &profileSession{ctx: ctx, cancel: cancel, id: u.ID, scope: u.Inbounds}
	}
}

// Called under entryLaunchMu. Only a published credential may arm a path.
func (a *Adapter) bindProfilePaths() {
	for _, p := range a.profilePaths {
		a.mu.Lock()
		u := a.users[p.owner]
		a.mu.Unlock()
		p.bind(u)
	}
}

func newProfileTCP(target, owner string) (*profileTCP, error) {
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := &profileTCP{listener: l, cancel: cancel, owner: owner}
	p.done.Add(1)
	go func() {
		defer p.done.Done()
		for {
			c, e := l.AcceptTCP()
			if e != nil {
				if ctx.Err() != nil {
					return
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(100 * time.Millisecond):
				}
				continue
			}
			p.mu.Lock()
			session := p.current
			if session != nil {
				session.done.Add(1)
			}
			p.mu.Unlock()
			if session == nil {
				_ = c.Close()
				continue
			}
			go func() { defer session.done.Done(); forwardProfile(session.ctx, c, target) }()
		}
	}()
	return p, nil
}

func forwardProfile(ctx context.Context, c *net.TCPConn, target string) {
	defer c.Close()
	d := net.Dialer{Timeout: 5 * time.Second}
	network := "tcp4"
	if strings.HasPrefix(target, "@ice-entry-") {
		network = "unix"
	}
	conn, e := d.DialContext(ctx, network, target)
	if e != nil {
		return
	}
	upstream := conn.(interface {
		net.Conn
		CloseWrite() error
	})
	defer upstream.Close()
	// Both copies may be blocked on idle TCP connections. Do not wait
	// for any further traffic, or for the client to acknowledge the FIN.
	stop := context.AfterFunc(ctx, func() { _ = c.Close(); _ = upstream.Close() })
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(upstream, c)
		_ = upstream.CloseWrite()
	}()
	_, _ = io.Copy(c, upstream)
	_ = c.CloseWrite()
	<-done
}

func (p *profileTCP) close() {
	p.cancel()
	_ = p.listener.Close()
	p.done.Wait()
	p.bind(xrayClient{})
}

type profilePaths map[string]*profilePath

func (paths profilePaths) retireExcept(keep profilePaths) {
	for tag, p := range paths {
		if keep[tag] == nil || keep[tag].profileTCP != p.profileTCP {
			p.close()
		}
	}
}
