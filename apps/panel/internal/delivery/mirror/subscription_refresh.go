package mirror

import (
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// A pending entry remains addressable through the last publication check.
// Even if a newer source proof clears its hash, a competing registration
// cannot be forgotten between device authorization and the response.
type deviceProof struct {
	pending   *pendingHWID
	hash      string
	confirmed uint64
}

// WatchSubscriptionDevice binds the request to its owner's HWID decisions.
// Call the release function when the request returns.
func (m *Mirror) WatchSubscriptionDevice(p *Prepared, hash string) func() {
	m.mu.Lock()
	defer m.mu.Unlock()
	token := p.User.TokenSHA256
	if u, ok := m.users[token]; !ok || u.ID != p.User.ID || hash == "" {
		return nil
	}
	if m.hwidChecks == nil {
		m.hwidChecks = make(map[string]*pendingHWID)
	}
	pending := m.hwidChecks[token]
	if pending == nil {
		pending = &pendingHWID{userID: p.User.ID}
		m.hwidChecks[token] = pending
	}
	pending.publishing++
	p.device = &deviceProof{pending: pending, hash: hash, confirmed: pending.confirmed}
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.hwidChecks[token] == pending {
			pending.publishing--
			m.forgetIdleHWIDCheck(token, pending)
		}
	}
}

func (p Prepared) deviceCurrentLocked(m *Mirror) bool {
	proof := p.device
	if proof == nil {
		return true
	}
	check := m.hwidChecks[p.User.TokenSHA256]
	return check == proof.pending && check.userID == p.User.ID && check.inFlight == 0 &&
		(check.confirmed == proof.confirmed || check.confirmed == proof.confirmed+1 && check.hash == proof.hash)
}

// RefreshSubscription reuses a device decision at most once. The old
// Prepared never becomes current again. No device RPC or waiting on a miss.
func (m *Mirror) RefreshSubscription(p Prepared, now time.Time) (Prepared, error) {
	if p.refreshed {
		return p, ErrCatalogUnavailable
	}
	if !p.publishUntil.IsZero() && !now.Before(p.publishUntil) {
		return p, ErrCatalogUnavailable
	}
	m.mu.RLock()
	same := p.installed == m.installed
	checked := m.checkedAt
	m.mu.RUnlock()
	if same {
		if p.checked {
			return p, ErrCatalogUnavailable
		}
		p.checked = true
		if p.productAccess != nil && now.Before(checked) {
			return p, ErrCatalogUnavailable
		}
		p.productCheckedAt = checked
		p.publishUntil = p.accessDeadline(now, time.Time{})
		return p, nil
	}
	s, err := m.lookup(p.User.TokenSHA256)
	if err != nil {
		return p, err
	}
	if s.productAccess != nil && now.Before(s.productCheckedAt) || s.User.ID != p.User.ID || s.User.RevokedAt != nil || s.User.Status != "active" ||
		s.User.ExpireAt != nil && !s.User.ExpireAt.After(now) || !s.withinScope(p, now) {
		return p, ErrCatalogUnavailable
	}
	next, err := s.prepare(p.request)
	if err != nil || next.Format != p.Format {
		return p, ErrCatalogUnavailable
	}
	// The request and the complete template settings are unchanged.
	// Retain the selected frame, including its hidden-host policy.
	next.frame = p.frame
	next.checked = true
	next.refreshed = true
	next.device = p.device
	next.publishUntil = next.accessDeadline(now, p.accessDeadline(now, p.publishUntil))
	return next, nil
}

func (s Subscriber) withinScope(p Prepared, now time.Time) bool {
	if s.User.Credentials != p.User.Credentials || s.User.Username != p.User.Username ||
		!reflect.DeepEqual(s.User.HWID, p.User.HWID) || !reflect.DeepEqual(s.User.HwidDeviceLimit, p.User.HwidDeviceLimit) ||
		!slices.Equal(s.memberships, p.memberships) || !slices.Equal(s.User.EnabledProtocols, p.User.EnabledProtocols) ||
		!reflect.DeepEqual(s.settings, p.settings) || s.effectivePreset(p.request.Routing) != p.effectivePreset(p.request.Routing) ||
		(s.productAccess == nil) != (p.productAccess == nil) {
		return false
	}
	for _, squad := range s.memberships {
		if !reflect.DeepEqual(s.grants[squad], p.grants[squad]) {
			return false
		}
	}
	before := make(map[string]*indexedHost)
	oldHosts := p.selectHosts(now, p.priorAllowsHost)
	for _, h := range oldHosts {
		if h.ID == "" || before[h.ID] != nil {
			return false
		}
		before[h.ID] = h
	}
	labelsChanged, checkRoutes := false, false
	newHosts := s.eligibleHosts(now)
	for _, h := range newHosts {
		old := before[h.ID]
		if old == nil {
			return false
		}
		if !reflect.DeepEqual(old, h) {
			// An operator may relabel the control link during a policy
			// change. Only an explicit RAW VLESS file can reuse the check.
			if h.Kind != "vless" && h.Kind != "cascade-vless" {
				return false
			}
			prior := *old
			prior.Remark, prior.Link.Name = h.Remark, h.Link.Name
			if !reflect.DeepEqual(&prior, h) {
				return false
			}
			labelsChanged = true
		}
		delete(before, h.ID)
		if s.productAccess != nil {
			id, err := uuid.Parse(h.BindingID)
			if err != nil || s.productAccess.Managed(id) != p.productAccess.Managed(id) {
				return false
			}
		}
		checkRoutes = checkRoutes || h.CascadeID != "" || h.ChainGate != ""
		key := awgPeerKey{s.User.ID, h.ProfileID}
		if s.awgPeers[key] != p.awgPeers[key] {
			return false
		}
	}
	if labelsChanged || checkRoutes && !reflect.DeepEqual(s.routes, p.routes) {
		if s.routes == nil || p.routes == nil || !reflect.DeepEqual(s.routes.plans, p.routes.plans) ||
			p.Format != "raw" || p.request.Format != "raw" || strings.Contains(strings.ToLower(p.request.Accept), "text/html") || len(p.request.Protocols) != 0 {
			return false
		}
		return s.rawSubset(p, oldHosts, newHosts)
	}
	// Removing a candidate can promote a previously excluded node.
	if len(before) == 0 {
		return true
	}
	switch p.Format {
	case "outline", "wgconf", "amneziavpn":
		// The first remaining host may represent a different credential.
		return false
	}
	return p.request.TopN == 0 && (s.settings == nil || s.settings.EntryPoolSize == 0 && !s.settings.PerNode)
}

// A policy change can remove tagged entries, promote another endpoint or
// expose an untagged legacy key. Compare RAW identities only after the
// structural checks above. Old lines can veto a refresh but are never sent.
func (s Subscriber) rawSubset(p Prepared, oldHosts, newHosts []*indexedHost) bool {
	type identity struct{ hostID, uri string }
	counts := make(map[identity]int)
	collect := func(sub Subscriber, hosts []*indexedHost, delta int) bool {
		rows, err := sub.rowsForHosts(hosts, "raw", false, false, p.request.TopN, p.request.ClientCountry)
		if err != nil {
			return false
		}
		ok := true
		err = sub.visitLineURIs(rows, "raw", strings.HasPrefix(p.request.UserAgent, "Happ/"), func(h *indexedHost, uri string) {
			if strings.HasPrefix(uri, "vless://") {
				uri, _, _ = strings.Cut(uri, "#")
			}
			key := identity{h.ID, uri}
			counts[key] += delta
			if counts[key] < 0 {
				ok = false
			}
		})
		return err == nil && ok
	}
	return collect(p.Subscriber, oldHosts, 1) && collect(s, newHosts, -1)
}

// Include the original terms as well as any refreshed ones. A later
// extension cannot lengthen this request's authorization.
func (s Subscriber) accessDeadline(now, limit time.Time) time.Time {
	earlier := func(t time.Time) {
		if !t.IsZero() && (limit.IsZero() || t.Before(limit)) {
			limit = t
		}
	}
	if s.User.ExpireAt != nil {
		earlier(*s.User.ExpireAt)
	}
	if s.productAccess == nil {
		return limit
	}
	for _, a := range s.productAccess.Assignments {
		if a.Revoked || a.Denied || (!a.ExpiresAt.After(now) && a.PersonalUntil <= now.UnixMilli()) {
			continue
		}
		if a.UserID.String() != s.User.ID && !slices.Contains(s.memberships, a.SquadID.String()) {
			continue
		}
		if a.ExpiresAt.After(now) {
			earlier(a.ExpiresAt)
		}
		if a.PersonalUntil > now.UnixMilli() {
			earlier(time.UnixMilli(a.PersonalUntil))
		}
	}
	return limit
}

// Publication is the last authorization point, before logging or writing.
// Never hold the mirror lock across rendering, journal I/O or net/http.
func (m *Mirror) CanPublish(p Prepared, rendered time.Time) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	now := m.clock.Now()
	if !p.checked || p.installed != m.installed || m.fingerprint == "" || m.expiredLocked(now) ||
		!p.deviceCurrentLocked(m) || now.Before(rendered) || !p.publishUntil.IsZero() && !now.Before(p.publishUntil) {
		return false
	}
	// When already stale at render time the managed rows were excluded.
	// Do not invalidate the remaining legacy rows in that case.
	until := p.productCheckedAt.Add(productAccessFreshness)
	return p.productAccess == nil || !rendered.Before(p.productCheckedAt) && (!rendered.Before(until) || now.Before(until))
}
