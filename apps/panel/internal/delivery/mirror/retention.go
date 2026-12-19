package mirror

import (
	"errors"
	"time"
)

const (
	retention        = 30 * 24 * time.Hour
	retentionWarning = 24 * time.Hour
	warningMessage   = "subscription snapshot expires within 24 hours"
)

// ErrSnapshotExpired means that the API has not confirmed the held data in 30 days.
var ErrSnapshotExpired = errors.New("subscription snapshot expired")

var ErrSnapshotSuperseded = errors.New("subscription snapshot predates the accepted revision")

var ErrReadProofRequired = errors.New("snapshot requires confirmation of a fresh source read")

type proofKind uint8

const (
	localBuild    proofKind = iota
	publisherTime           // compatibility with publishers without a request-bound proof
	readAfterRequest
)

type sourceProof struct {
	at          time.Time
	fingerprint string
}

func (m *Mirror) checkProof(fp string, at, now time.Time, kind proofKind) error {
	if kind == publisherTime {
		if m.requireReadProof {
			return ErrReadProofRequired
		}
		if at.After(now) {
			// An old publisher cannot establish the order of its snapshots after
			// a forward clock jump. Discard its grants pending a verified read.
			m.requireReadProof = true
			m.heldData = heldData{}
			m.generation++
			m.alarm = ErrReadProofRequired.Error()
			return ErrReadProofRequired
		}
	}
	if !now.Before(at.Add(retention)) {
		return ErrSnapshotExpired
	}
	if kind == publisherTime && (at.Before(m.proof.at) || at.Equal(m.proof.at) && fp != m.proof.fingerprint) {
		return ErrSnapshotSuperseded
	}
	return nil
}

func (m *Mirror) acceptProof(fp string, at time.Time, kind proofKind) {
	m.proof = sourceProof{at: at, fingerprint: fp}
	if kind == readAfterRequest {
		m.requireReadProof = true
	}
}

func (m *Mirror) pollBase() (string, uint64) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.fingerprint, m.generation
}

func (m *Mirror) expiredLocked(now time.Time) bool {
	return m.fingerprint != "" && !now.Before(m.checkedAt.Add(retention))
}

func (m *Mirror) confirm(fp string, checked time.Time) {
	_ = m.confirmAt(fp, checked, publisherTime, nil)
}

func (m *Mirror) confirmAt(fp string, checked time.Time, kind proofKind, requestedAt *uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if fp != m.fingerprint || fp == "" || requestedAt != nil && *requestedAt != m.generation {
		return ErrSnapshotSuperseded
	}
	if err := m.checkProof(fp, checked, m.clock.Now(), kind); err != nil {
		return err
	}
	if checked.After(m.checkedAt) || kind == readAfterRequest {
		m.acceptProof(fp, checked, kind)
		m.checkedAt = checked
		m.generation++
		m.alarm = "" // The API has confirmed that the version we can serve is current.
	}
	return nil
}
