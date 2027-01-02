package mirror

import (
	"slices"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

// pendingHWID tracks one confirmed addition and the checks currently in flight
// for the same token and user. All fields are protected by Mirror.mu.
type pendingHWID struct {
	publishing   int
	userID       string
	hash         string
	inFlight     int
	confirmAfter time.Time
	confirmed    uint64
	ambiguous    bool
}

func containsHWID(roster *contract.HWIDSnapshot, hash string) bool {
	if roster == nil || hash == "" {
		return false
	}
	_, found := slices.BinarySearch(roster.DeviceHashes, hash)
	return found
}

// RecheckKnownHWID reports whether a device known to the prepared request
// needs authorization because its roster may have changed.
func (m *Mirror) RecheckKnownHWID(tokenHash, userID, hash string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	user, found := m.users[tokenHash]
	if !found || user.ID != userID || m.expiredLocked(m.clock.Now()) {
		return true
	}
	pending := m.hwidChecks[tokenHash]
	return (pending != nil && (pending.inFlight > 0 || pending.hash != "")) || !containsHWID(user.HWID, hash)
}

// TrackNewHWID tracks an online check for a device absent from the prepared
// roster. Complete it with true only for an explicit limited allowance.
func (m *Mirror) TrackNewHWID(tokenHash, userID, hash string) func(bool) {
	complete := m.trackHWIDCheck(tokenHash, userID, hash, false)
	if complete == nil {
		return nil
	}
	return func(allowed bool) { complete(allowed, false) }
}

// TrackKnownHWID tracks a recheck for a device in the prepared roster.
// Complete it with the limited allowance and the authority's touch receipt.
func (m *Mirror) TrackKnownHWID(tokenHash, userID, hash string) func(bool, bool) {
	return m.trackHWIDCheck(tokenHash, userID, hash, true)
}

func (m *Mirror) trackHWIDCheck(tokenHash, userID, hash string, knownInPrepared bool) func(bool, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	user, found := m.users[tokenHash]
	if !found || user.ID != userID || m.expiredLocked(m.clock.Now()) {
		return nil
	}
	if m.hwidChecks == nil {
		m.hwidChecks = make(map[string]*pendingHWID)
	}
	pending := m.hwidChecks[tokenHash]
	if pending == nil {
		pending = &pendingHWID{userID: userID}
		m.hwidChecks[tokenHash] = pending
	}
	confirmedBefore := pending.confirmed
	previousHash := pending.hash
	known := knownInPrepared || containsHWID(user.HWID, hash)
	pending.inFlight++
	return func(allowed, touched bool) {
		m.mu.Lock()
		defer m.mu.Unlock()
		// An install that dropped this identity or discarded the held data
		// detaches the check even if the same identity later returns.
		if m.hwidChecks[tokenHash] != pending {
			return
		}
		pending.inFlight--
		now := m.clock.Now()
		current := m.users[tokenHash]
		rosterUnchangedByCheck := knownInPrepared && touched && current.ID == userID && containsHWID(current.HWID, hash)
		if allowed && !m.expiredLocked(now) && !rosterUnchangedByCheck {
			// A delayed response can be older than another commit, and a
			// re-registered hash can also appear in a pre-deletion snapshot.
			distinctPrevious := previousHash != "" && previousHash != hash
			overlapping := pending.confirmed != confirmedBefore && pending.hash != hash
			if known || distinctPrevious || overlapping {
				pending.ambiguous = true
			}
			pending.hash = hash
			pending.confirmed++
			if now.After(pending.confirmAfter) {
				pending.confirmAfter = now
			}
		}
		m.forgetIdleHWIDCheck(tokenHash, pending)
	}
}

func (d *heldData) forgetIdleHWIDCheck(tokenHash string, pending *pendingHWID) {
	if pending.hash == "" && pending.inFlight == 0 && pending.publishing == 0 {
		delete(d.hwidChecks, tokenHash)
		if len(d.hwidChecks) == 0 {
			d.hwidChecks = nil
		}
	}
}

// reconcileHWIDChecks runs under Mirror.mu. Only request-bound proof can
// supersede an allowance when the installed roster does not contain its hash.
func (d *heldData) reconcileHWIDChecks(checkedAt time.Time, installed bool) {
	for tokenHash, pending := range d.hwidChecks {
		user, found := d.users[tokenHash]
		if !found || user.ID != pending.userID {
			delete(d.hwidChecks, tokenHash)
			continue
		}
		freshRead := user.HWID != nil && !checkedAt.IsZero() && checkedAt.After(pending.confirmAfter)
		matchingRoster := installed && !pending.ambiguous && containsHWID(user.HWID, pending.hash)
		if freshRead || matchingRoster {
			pending.hash = ""
			pending.confirmAfter = time.Time{}
			pending.ambiguous = false
		}
		d.forgetIdleHWIDCheck(tokenHash, pending)
	}
	if len(d.hwidChecks) == 0 {
		d.hwidChecks = nil
	}
}
