package app

import (
	"context"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// installPanelIP resolves the panel egress address before the write transaction.
// Only successful probes are cached. Concurrent registrations share the probe.
type installPanelIP struct {
	override string
	urls     []string
	client   *http.Client
	now      func() time.Time
	mu       sync.Mutex
	value    string
	expires  time.Time
	active   *ipProbe
}
type ipProbe struct {
	done   chan struct{}
	result string
}

func newInstallPanelIP(override string) *installPanelIP {
	return &installPanelIP{override: strings.TrimSpace(override), urls: []string{"https://api.ipify.org", "https://icanhazip.com", "https://ifconfig.me/ip"}, client: &http.Client{Timeout: 3 * time.Second}, now: time.Now}
}
func (s *installPanelIP) resolve(ctx context.Context) string {
	if s.override != "" {
		return s.override
	}
	s.mu.Lock()
	if s.value != "" && s.now().Before(s.expires) {
		v := s.value
		s.mu.Unlock()
		return v
	}
	if p := s.active; p != nil {
		s.mu.Unlock()
		select {
		case <-p.done:
			return p.result
		case <-ctx.Done():
			return ""
		}
	}
	p := &ipProbe{done: make(chan struct{})}
	s.active = p
	s.mu.Unlock()
	v := s.probe(ctx)
	s.mu.Lock()
	if v != "" {
		s.value = v
		s.expires = s.now().Add(30 * time.Minute)
	}
	p.result = v
	s.active = nil
	close(p.done)
	s.mu.Unlock()
	return v
}
func (s *installPanelIP) probe(ctx context.Context) string {
	for _, u := range s.urls {
		if ctx.Err() != nil {
			break
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			continue
		}
		req.Header.Set("User-Agent", "Iceslab/1.0 (panel-ip probe)")
		res, err := s.client.Do(req)
		if err != nil {
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(res.Body, 128))
		_ = res.Body.Close()
		if err != nil || len(raw) >= 128 || res.StatusCode < 200 || res.StatusCode >= 300 {
			continue
		}
		v := strings.TrimSpace(string(raw))
		addr, err := netip.ParseAddr(v)
		if err == nil && addr.Zone() == "" {
			return v
		}
	}
	return ""
}
