package app

import (
	"crypto/sha256"
	"encoding/json"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/clientip"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

type subscriptionKey struct {
	ip    netip.Addr
	token [32]byte
}
type subscriptionWindow struct {
	key   subscriptionKey
	until time.Time
	count int
}

// Local comparison listener only. Count socket peers, never untrusted forwarding
// headers. A public multi-replica edge needs a shared budget and trusted peer policy.
func limitSubscription(next http.Handler, prefix string, perIP, perToken int, now func() time.Time) http.Handler {
	if perIP <= 0 {
		perIP = 120
	}
	if perToken <= 0 {
		perToken = 30
	}
	path := strings.TrimSuffix(prefix, "/") + "/"
	var mu sync.Mutex
	windows := make(map[subscriptionKey]*subscriptionWindow)
	var expiry []*subscriptionWindow
	take := func(key subscriptionKey, max int, at time.Time) int {
		w := windows[key]
		if w == nil {
			// All windows have equal duration, so insertion order is expiry order.
			if len(windows) >= 65536 {
				return 60
			}
			w = &subscriptionWindow{key: key, until: at.Add(time.Minute)}
			windows[key] = w
			expiry = append(expiry, w)
		}
		if w.count >= max {
			return int((w.until.Sub(at) + time.Second - 1) / time.Second)
		}
		w.count++
		return 0
	}
	check := func(ip netip.Addr, token string) (bool, int) {
		digest := sha256.Sum256([]byte(token))
		mu.Lock()
		defer mu.Unlock()
		at := now()
		for len(expiry) > 0 && !expiry[0].until.After(at) {
			delete(windows, expiry[0].key)
			expiry[0] = nil
			expiry = expiry[1:]
		}
		if take(subscriptionKey{ip: ip}, perIP, at) > 0 {
			return true, 60
		}
		return false, take(subscriptionKey{ip: ip, token: digest}, perToken, at)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tail, ok := strings.CutPrefix(r.URL.EscapedPath(), path)
		raw, slug, hasSlug := strings.Cut(tail, "/")
		if !ok || raw == "" || strings.Contains(slug, "/") || (hasSlug && slug == "") || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
			next.ServeHTTP(w, r)
			return
		}
		ip, err := netip.ParseAddrPort(r.RemoteAddr)
		if err != nil {
			http.Error(w, "invalid peer", http.StatusBadRequest)
			return
		}
		token, err := url.PathUnescape(raw)
		if err != nil {
			http.Error(w, "invalid path", http.StatusBadRequest)
			return
		}
		byIP, wait := check(ip.Addr().Unmap(), token)
		if wait == 0 {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Retry-After", strconv.Itoa(wait))
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusTooManyRequests)
		if r.Method == http.MethodHead {
			return
		}
		if byIP {
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "RATE_LIMIT", "message": "Too many requests from this IP"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "RATE_LIMITED", "message": "Rate limit exceeded, retry in " + strconv.Itoa(wait) + " seconds", "retryAfterSeconds": wait})
	})
}

// Only an explicitly configured local proxy may supply the client chain.
func subscriptionPeer(next http.Handler, hops int) http.Handler {
	if hops <= 0 {
		return next
	}
	resolver := clientip.New(hops)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, err := netip.ParseAddrPort(r.RemoteAddr)
		if err != nil || !peer.Addr().IsLoopback() {
			next.ServeHTTP(w, r)
			return
		}
		ip, err := netip.ParseAddr(resolver.From(r.RemoteAddr, r.Header.Values("X-Forwarded-For")))
		if err != nil || ip.Zone() != "" {
			http.Error(w, "invalid client address", 400)
			return
		}
		req := r.Clone(r.Context())
		req.RemoteAddr = netip.AddrPortFrom(ip.Unmap(), peer.Port()).String()
		next.ServeHTTP(w, req)
	})
}
