// Package mirror is the snapshot as the role `sub` holds it: in memory only (В8),
// replaced whole when a newer build arrives, kept as it is when the new one cannot
// be read (Bk-173). DirectBody renders the first explicit client formats.
package mirror

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

// Mirror is the held snapshot.
type Mirror struct {
	clock   kernel.Clock
	buildMu sync.Mutex // Bound memory to one incoming set of indexes.
	mu      sync.RWMutex
	heldData
	alarm string
	// Keep only the most recent proof, even after all account data has expired.
	proof                sourceProof
	requireProductAccess atomic.Bool // a v1 rollback cannot restore unrestricted bindings
	requireReadProof     bool        // keep the proof requirement across expiry and publisher restarts
	generation           uint64
	installed            chan struct{}
	subscriptionWaiters  chan struct{}
}

// Keep all snapshot-derived records together so expiry releases every index.
type heldData struct {
	productCurrent *atomic.Bool
	productAccess  *productaccess.Policy
	policy         *requestIndex
	checkedAt      time.Time
	fingerprint    string
	taggedSnapshot bool // fingerprint verified against the HTTP body
	builtAt        time.Time
	receivedAt     time.Time
	users          map[string]contract.UserRecord
	hwidChecks     map[string]*pendingHWID
	squadPresets   map[string]presetChoice
	squads         int
	grants         map[string]hostGrant
	hosts          map[string][]indexedHost
	routes         *cascadeIndex
	awgPeers       map[awgPeerKey]string
	deviceOnlyAWG  map[awgPeerKey]bool
	settings       *snapshot.DirectSettings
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
	return &Mirror{clock: clock, installed: make(chan struct{}), subscriptionWaiters: make(chan struct{}, 64)}
}

// Apply takes the outcome of reading a build. A build that cannot be read leaves the
// held one in place: a newer api's format raises the alarm the panel shows, a broken
// stream is just tried again.
func (m *Mirror) Apply(fingerprint string, s snapshot.Snapshot, readErr error) error {
	return m.install(fingerprint, s, readErr, m.clock.Now(), localBuild, nil)
}

func (m *Mirror) applyConfirmed(fingerprint string, s snapshot.Snapshot, readErr error, checkedAt time.Time) error {
	return m.install(fingerprint, s, readErr, checkedAt, publisherTime, nil)
}

func (m *Mirror) install(fingerprint string, s snapshot.Snapshot, readErr error, checkedAt time.Time, kind proofKind, requestedAt *uint64) error {
	m.buildMu.Lock()
	defer m.buildMu.Unlock()

	m.mu.Lock()
	err := m.validateInstallLocked(fingerprint, readErr, checkedAt, m.clock.Now(), kind, requestedAt)
	m.mu.Unlock()
	if err != nil {
		return err
	}
	next, indexErr := indexSnapshot(s)

	m.mu.Lock()
	defer m.mu.Unlock()
	// Readers can confirm or expire the previous generation during indexing.
	// Validate again before publishing any account or reporting an index error.
	now := m.clock.Now()
	if err := m.validateInstallLocked(fingerprint, nil, checkedAt, now, kind, requestedAt); err != nil {
		return err
	}
	if indexErr == nil && m.requireProductAccess.Load() && next.productAccess == nil {
		indexErr = fmt.Errorf("%w: product access catalog disappeared", snapshot.ErrBroken)
	}
	if indexErr == nil && next.productAccess != nil && kind == readAfterRequest &&
		m.requireProductAccess.Load() && (checkedAt.Before(m.proof.at) || checkedAt.Equal(m.proof.at) && fingerprint != m.proof.fingerprint) {
		return ErrSnapshotSuperseded
	}
	if indexErr != nil {
		m.alarm = indexErr.Error()
		m.generation++
		return indexErr
	}
	next.fingerprint, next.checkedAt, next.receivedAt = fingerprint, checkedAt, now
	next.taggedSnapshot = requestedAt != nil
	if m.productCurrent != nil {
		m.productCurrent.Store(false)
	}
	if next.productAccess != nil {
		next.productCurrent = new(atomic.Bool)
		next.productCurrent.Store(true)
	}
	if !m.expiredLocked(now) {
		next.hwidChecks = m.hwidChecks
		var sourceReadAt time.Time
		if next.taggedSnapshot && kind == readAfterRequest {
			sourceReadAt = checkedAt
		}
		next.reconcileHWIDChecks(sourceReadAt, true)
	}
	m.heldData = next
	if next.productAccess != nil {
		m.requireProductAccess.Store(true)
	}
	close(m.installed)
	m.installed = make(chan struct{})
	m.acceptProof(fingerprint, checkedAt, kind)
	m.generation++
	m.alarm = ""
	return nil
}

func (m *Mirror) validateInstallLocked(fingerprint string, readErr error, checkedAt, now time.Time, kind proofKind, requestedAt *uint64) error {
	if requestedAt != nil && *requestedAt != m.generation {
		return ErrSnapshotSuperseded
	}
	switch {
	case errors.Is(readErr, snapshot.ErrUnknownFormat):
		m.alarm = readErr.Error()
		m.generation++ // Older concurrent replies cannot clear this observation.
		return readErr
	case readErr != nil:
		return readErr
	}
	return m.checkProof(fingerprint, checkedAt, now, kind)
}

func indexSnapshot(s snapshot.Snapshot) (heldData, error) {
	if err := snapshot.ValidateProductAccess(s.ProductAccess); err != nil {
		return heldData{}, fmt.Errorf("index product access: %w", err)
	}
	var products *productaccess.Policy
	if s.ProductAccess != nil && len(s.ProductAccess.Bindings) > 0 {
		products = &productaccess.Policy{
			Bindings:    slices.Clone(s.ProductAccess.Bindings),
			Assignments: slices.Clone(s.ProductAccess.Assignments),
		}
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
		return heldData{}, err
	}
	peers := make(map[awgPeerKey]string, len(s.AWGPeers))
	for _, peer := range s.AWGPeers {
		key := awgPeerKey{peer.UserID, peer.ProfileID}
		if prior, ok := peers[key]; ok && prior != peer.IP {
			peers[key] = ""
		} else {
			peers[key] = peer.IP
		}
	}
	deviceOnly := make(map[awgPeerKey]bool)
	for user, profiles := range s.DeviceOnlyAWG {
		for _, profile := range profiles {
			key := awgPeerKey{user, profile}
			if _, legacy := peers[key]; !legacy && user != "" && profile != "" {
				deviceOnly[key] = true
			}
		}
	}
	settings := cloneSettings(s.DirectSettings)
	return heldData{
		productAccess: products, builtAt: s.BuiltAt, users: users, squads: len(s.Squads), grants: grants,
		hosts: directIndex(s.DirectHosts, routes), routes: routes, awgPeers: peers, deviceOnlyAWG: deviceOnly,
		squadPresets: squadPresets, settings: settings, policy: indexPolicy(settings),
	}, nil
}

// Subscriber pairs a user with the immutable squad grants of the same snapshot.
type Subscriber struct {
	installed        <-chan struct{}
	managedSeen      *atomic.Bool
	productCurrent   *atomic.Bool
	productCheckedAt time.Time
	productAccess    *productaccess.Policy
	policy           *requestIndex
	squadPresets     map[string]presetChoice
	User             contract.UserRecord
	memberships      []string
	grants           map[string]hostGrant
	hosts            map[string][]indexedHost
	routes           *cascadeIndex
	awgPeers         map[awgPeerKey]string
	deviceOnlyAWG    map[awgPeerKey]bool
	settings         *snapshot.DirectSettings
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneUser(u contract.UserRecord) contract.UserRecord {
	if u.HWID != nil {
		u.HWID = &contract.HWIDSnapshot{Limit: clonePtr(u.HWID.Limit), DeviceHashes: slices.Clone(u.HWID.DeviceHashes)}
	}
	u.TrafficUsedBytes = clonePtr(u.TrafficUsedBytes)
	u.SquadIDs = slices.Clone(u.SquadIDs)
	u.EnabledProtocols = slices.Clone(u.EnabledProtocols)
	u.ExpireAt, u.RevokedAt = clonePtr(u.ExpireAt), clonePtr(u.RevokedAt)
	u.TrafficLimitBytes, u.HwidDeviceLimit = clonePtr(u.TrafficLimitBytes), clonePtr(u.HwidDeviceLimit)
	u.RoutingPreset, u.CustomRoutingPresetID = clonePtr(u.RoutingPreset), clonePtr(u.CustomRoutingPresetID)
	return u
}

// Lookup pins one snapshot for the request, including all its candidate hosts.
func (m *Mirror) Lookup(tokenSHA256 string) (Subscriber, bool) {
	s, err := m.lookup(tokenSHA256)
	return s, err == nil
}

func (m *Mirror) lookup(tokenSHA256 string) (Subscriber, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.fingerprint == "" || m.expiredLocked(m.clock.Now()) {
		return Subscriber{}, ErrCatalogUnavailable
	}
	u, ok := m.users[tokenSHA256]
	if !ok || tokenSHA256 == "" {
		return Subscriber{}, fmt.Errorf("look up subscriber: %w", kernel.Refuse("NOT_FOUND", "Subscription not found"))
	}
	return Subscriber{installed: m.installed, managedSeen: &m.requireProductAccess, productCurrent: m.productCurrent, productCheckedAt: m.checkedAt, productAccess: m.productAccess, policy: m.policy, User: cloneUser(u), squadPresets: m.squadPresets, memberships: u.SquadIDs, grants: m.grants, hosts: m.hosts, settings: m.settings, routes: m.routes, awgPeers: m.awgPeers, deviceOnlyAWG: m.deviceOnlyAWG}, nil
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
	CheckedAt   time.Time
	ExpiresAt   time.Time
	Expiring    bool
	Users       int
	Squads      int
	// Alarm explains a rejected snapshot or a retention warning.
	Alarm string
}

// State is the mirror now.
func (m *Mirror) State() State {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.clock.Now()
	if m.expiredLocked(now) {
		m.discardHeldLocked()
		m.generation++
		m.alarm = ErrSnapshotExpired.Error()
	}
	state := State{
		Fingerprint: m.fingerprint, BuiltAt: m.builtAt, ReceivedAt: m.receivedAt, CheckedAt: m.checkedAt,
		Users: len(m.users), Squads: m.squads, Alarm: m.alarm,
	}
	if m.fingerprint != "" {
		state.ExpiresAt = m.checkedAt.Add(retention)
		state.Expiring = !now.Before(state.ExpiresAt.Add(-retentionWarning))
		if state.Expiring && state.Alarm == "" {
			state.Alarm = warningMessage
		}
	}
	return state
}

// Fingerprint is what the mirror holds, "" before the first snapshot.
func (m *Mirror) Fingerprint() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.fingerprint
}
