package mirror

import (
	"errors"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

type retentionClock struct{ now time.Time }

func (c *retentionClock) Now() time.Time { return c.now }

func TestOfflineRetentionRequiresConfirmationOfCurrentData(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c := &retentionClock{now: at}
	m := New(c)
	s := snapshot.Snapshot{BuiltAt: at, Users: []contract.UserRecord{{ID: "one", TokenSHA256: "known"}}}
	if err := m.Apply("v1", s, nil); err != nil {
		t.Fatal(err)
	}
	c.now = at.Add(29 * 24 * time.Hour)
	m.confirm("v1", c.now)
	m.confirm("other", c.now.Add(retention))
	c.now = c.now.Add(retention - time.Nanosecond)
	if _, ok := m.Lookup("known"); !ok {
		t.Fatal("lost confirmed snapshot too early")
	}
	c.now = c.now.Add(time.Nanosecond)
	m.confirm("v1", at)
	if _, ok := m.Lookup("known"); ok {
		t.Fatal("expired snapshot still served")
	}
	m.State()
	if m.users != nil || m.settings != nil || m.grants != nil || m.Fingerprint() != "" {
		t.Fatal("expired data still held")
	}
	if err := m.applyConfirmed("v1", s, nil, at); !errors.Is(err, ErrSnapshotExpired) {
		t.Fatal("stale build revived deleted data", err)
	}
	if err := m.applyConfirmed("v2", s, nil, c.now); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Lookup("known"); !ok {
		t.Fatal("fresh build was not accepted")
	}
}
