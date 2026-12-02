// Package mirror is the snapshot as the role `sub` holds it: in memory only (В8),
// replaced whole when a newer build arrives, kept as it is when the new one cannot
// be read (Bk-173). DirectBody renders the first explicit client formats.
package mirror

import (
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

// Mirror is the held snapshot.
type Mirror struct {
	policy *requestIndex
	clock  kernel.Clock

	mu           sync.RWMutex
	fingerprint  string
	builtAt      time.Time
	receivedAt   time.Time
	users        map[string]contract.UserRecord
	squadPresets map[string]presetChoice
	squads       int
	grants       map[string]hostGrant
	hosts        map[string][]indexedHost
	routes       *cascadeIndex
	awgPeers     map[snapshot.AWGPeer]bool
	settings     *snapshot.DirectSettings
	alarm        string
}

type hostGrant struct {
	profiles map[string]struct{}
	hosts    map[string]struct{}
}

func idSet(ids []string) map[string]struct{} {
	out := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		out[id] = struct{}{}
	}
	return out
}

// New is an empty mirror: until the first snapshot it knows nobody.
func New(clock kernel.Clock) *Mirror {
	return &Mirror{clock: clock, users: map[string]contract.UserRecord{}}
}

// Apply takes the outcome of reading a build. A build that cannot be read leaves the
// held one in place: a newer api's format raises the alarm the panel shows, a broken
// stream is just tried again.
func (m *Mirror) Apply(fingerprint string, s snapshot.Snapshot, readErr error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case errors.Is(readErr, snapshot.ErrUnknownFormat):
		m.alarm = readErr.Error()
		return readErr
	case readErr != nil:
		return readErr
	}
	users := make(map[string]contract.UserRecord, len(s.Users))
	for _, u := range s.Users {
		users[u.TokenSHA256] = cloneUser(u)
	}
	squadPresets := make(map[string]presetChoice)
	grants := make(map[string]hostGrant, len(s.Squads))
	for _, squad := range s.Squads {
		if p := choosePreset(squad.RoutingPreset, squad.CustomRoutingPresetID); p.id != "" {
			squadPresets[squad.ID] = p
		}
		g := squad.HostGrant
		if g == nil || g.ProfileIDs == nil || g.HostIDs == nil {
			continue
		}
		grants[squad.ID] = hostGrant{profiles: idSet(g.ProfileIDs), hosts: idSet(g.HostIDs)}
	}
	routes, err := indexCascades(s.CascadeRecords, s.DirectHosts)
	if err != nil {
		m.alarm = err.Error()
		return err
	}
	peers := make(map[snapshot.AWGPeer]bool, len(s.AWGPeers))
	for _, peer := range s.AWGPeers {
		peers[peer] = true
	}
	m.awgPeers = peers
	m.routes = routes
	m.squadPresets = squadPresets
	m.settings = cloneSettings(s.DirectSettings)
	m.policy = indexPolicy(m.settings)
	m.users, m.squads, m.grants, m.hosts = users, len(s.Squads), grants, directIndex(s.DirectHosts, routes)
	m.fingerprint, m.builtAt, m.receivedAt = fingerprint, s.BuiltAt, m.clock.Now()
	m.alarm = ""
	return nil
}

// Subscriber pairs a user with the immutable squad grants of the same snapshot.
type Subscriber struct {
	policy       *requestIndex
	squadPresets map[string]presetChoice
	User         contract.UserRecord
	memberships  []string
	grants       map[string]hostGrant
	hosts        map[string][]indexedHost
	routes       *cascadeIndex
	awgPeers     map[snapshot.AWGPeer]bool
	settings     *snapshot.DirectSettings
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneUser(u contract.UserRecord) contract.UserRecord {
	u.SquadIDs = slices.Clone(u.SquadIDs)
	u.EnabledProtocols = slices.Clone(u.EnabledProtocols)
	u.ExpireAt, u.RevokedAt = clonePtr(u.ExpireAt), clonePtr(u.RevokedAt)
	u.TrafficLimitBytes, u.HwidDeviceLimit = clonePtr(u.TrafficLimitBytes), clonePtr(u.HwidDeviceLimit)
	u.RoutingPreset, u.CustomRoutingPresetID = clonePtr(u.RoutingPreset), clonePtr(u.CustomRoutingPresetID)
	return u
}

// Lookup pins one snapshot for the request, including all its candidate hosts.
func (m *Mirror) Lookup(tokenSHA256 string) (Subscriber, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	u, ok := m.users[tokenSHA256]
	if !ok || tokenSHA256 == "" {
		return Subscriber{}, false
	}
	return Subscriber{policy: m.policy, User: cloneUser(u), squadPresets: m.squadPresets, memberships: u.SquadIDs, grants: m.grants, hosts: m.hosts, settings: m.settings, routes: m.routes, awgPeers: m.awgPeers}, true
}

// ByToken finds a user by the sha256 of a subscription token.
func (m *Mirror) ByToken(tokenSHA256 string) (contract.UserRecord, bool) {
	s, ok := m.Lookup(tokenSHA256)
	return s.User, ok
}

// HostGrantingSquads returns the memberships that grant this binding's profile
// and this candidate host together. The caller supplies the host's actual profile
// and still has to check the user, binding, node, format and cascade restrictions.
func (s Subscriber) HostGrantingSquads(profileID, hostID string) []string {
	if profileID == "" || hostID == "" {
		return nil
	}
	var granted []string
	for _, squadID := range s.memberships {
		grant := s.grants[squadID]
		if _, ok := grant.profiles[profileID]; !ok {
			continue
		}
		if _, listed := grant.hosts[hostID]; listed || len(grant.hosts) == 0 {
			granted = append(granted, squadID)
		}
	}
	return granted
}

// State is what the mirror reports about itself.
type State struct {
	Fingerprint string
	BuiltAt     time.Time
	ReceivedAt  time.Time
	Users       int
	Squads      int
	// Alarm is set while the api sends a format this build cannot read.
	Alarm string
}

// State is the mirror now.
func (m *Mirror) State() State {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return State{
		Fingerprint: m.fingerprint, BuiltAt: m.builtAt, ReceivedAt: m.receivedAt,
		Users: len(m.users), Squads: m.squads, Alarm: m.alarm,
	}
}

// Fingerprint is what the mirror holds, "" before the first snapshot.
func (m *Mirror) Fingerprint() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.fingerprint
}
