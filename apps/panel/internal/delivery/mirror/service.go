// Package mirror is the snapshot as the role `sub` holds it: in memory only (В8),
// replaced whole when a newer build arrives, kept as it is when the new one cannot
// be read (Bk-173). It renders nothing yet: the formats come in slice 2.
package mirror

import (
	"errors"
	"sync"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

// Mirror is the held snapshot.
type Mirror struct {
	clock kernel.Clock

	mu          sync.RWMutex
	fingerprint string
	builtAt     time.Time
	receivedAt  time.Time
	users       map[string]contract.UserRecord
	squads      int
	alarm       string
}

// New is an empty mirror: until the first snapshot it knows nobody.
func New(clock kernel.Clock) *Mirror {
	return &Mirror{clock: clock, users: map[string]contract.UserRecord{}}
}

// Apply takes the outcome of reading a build. A build that cannot be read leaves the
// held one in place: a newer api's format raises the alarm the panel shows, a broken
// stream is just tried again.
func (m *Mirror) Apply(fingerprint string, s snapshot.Snapshot, readErr error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case errors.Is(readErr, snapshot.ErrUnknownFormat):
		m.alarm = readErr.Error()
		return
	case readErr != nil:
		return
	}
	users := make(map[string]contract.UserRecord, len(s.Users))
	for _, u := range s.Users {
		users[u.TokenSHA256] = u
	}
	m.users, m.squads = users, len(s.Squads)
	m.fingerprint, m.builtAt, m.receivedAt = fingerprint, s.BuiltAt, m.clock.Now()
	m.alarm = ""
}

// ByToken finds a user by the sha256 of a subscription token.
func (m *Mirror) ByToken(tokenSHA256 string) (contract.UserRecord, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	u, ok := m.users[tokenSHA256]
	return u, ok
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
