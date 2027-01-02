package app

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/journal"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
)

func TestSubHealthOfflineDeadlineAndJournal(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := start
	m := mirror.New(pageClockFunc(func() time.Time { return now }))
	if err := m.Apply("v", snapshot.Snapshot{BuiltAt: start}, nil); err != nil {
		t.Fatal(err)
	}
	queue := journal.NewQueue(1)
	for range 2 {
		queue.Record(uuid.New(), "plain", "", nil)
	}
	h := subHealth(m, "test", queue, nil)
	read := func() map[string]any {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", livenessPath, nil))
		var body map[string]any
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &body) != nil {
			t.Fatal("invalid liveness response")
		}
		return body
	}
	now = now.Add(29 * 24 * time.Hour)
	body := read()
	if body["retentionWarning"] != true || body["alarm"] == nil || body["checkedAt"] != "2026-01-01T00:00:00Z" ||
		body["expiresAt"] != "2026-01-31T00:00:00Z" ||
		body["journalCapacity"] != float64(1) || body["journalPending"] != float64(1) || body["journalDropped"] != float64(1) {
		t.Fatal("missing warning or journal count", body)
	}
	now = now.Add(24 * time.Hour)
	body = read()
	if body["snapshot"] != "" || body["alarm"] != mirror.ErrSnapshotExpired.Error() || body["checkedAt"] != nil || body["expiresAt"] != nil {
		t.Fatal("expired copy still reports a usable snapshot", body)
	}
}
