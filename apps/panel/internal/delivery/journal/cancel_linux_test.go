//go:build linux

package journal

import (
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func TestCancelBeforeWrite(t *testing.T) {
	dir := historyDir(t)
	h := testHistory(t, dir, 2)
	t.Cleanup(func() {
		if h != nil {
			h.Close()
		}
	})
	tx, err := h.Begin(uuid.New(), "raw", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	tx.CancelBeforeWrite()
	tx.CancelBeforeWrite()
	tx.Abort()
	late := httptest.NewRecorder()
	tx.WriteFile(late, "late")
	if late.Body.Len() != 0 || h.Status() != (HistoryStatus{}) {
		t.Fatal("cancelled response was written or consumed journal capacity")
	}
	owner := uuid.New()
	tx, err = h.Begin(owner, "raw", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	tx.WriteFile(response, "complete")
	tx.CancelBeforeWrite()
	if response.Body.String() != "complete" || h.Status() != (HistoryStatus{Pending: 1, Writes: 1}) {
		t.Fatal("full response did not commit exactly once")
	}
	check := func(history *History) {
		t.Helper()
		events := history.q.peek().Events
		if len(events) != 1 || events[0].Sequence != 1 || events[0].UserID != owner {
			t.Fatal("expected only the completed response at sequence 1")
		}
	}
	check(h)
	h.Close()
	h = nil
	reopened := testHistory(t, dir, 2)
	defer reopened.Close()
	if reopened.Status() != (HistoryStatus{Pending: 1}) {
		t.Fatal("unexpected state after reopen")
	}
	check(reopened)
}

func TestCancelBeforeWriteMissingStage(t *testing.T) {
	h := testHistory(t, historyDir(t), 1)
	defer h.Close()
	tx, err := h.Begin(uuid.New(), "raw", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.root.Remove(tx.file); err != nil {
		t.Fatal(err)
	}
	tx.CancelBeforeWrite()
	tx.CancelBeforeWrite()
	tx.Abort()
	if h.Status() != (HistoryStatus{Failed: true, Uncertain: 1}) {
		t.Fatal("missing staged file must stop the journal")
	}
	if _, err := h.Begin(uuid.New(), "raw", "", nil); err == nil {
		t.Fatal("failed history accepted a new transfer")
	}
}
