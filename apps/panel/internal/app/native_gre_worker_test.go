package app

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/nativegre"
)

type testNativeGRERecoveryStore struct {
	pages  [][]nativegre.RecoveryCandidate
	after  []nativegre.RecoveryCandidate
	calls  []uuid.UUID
	issue  map[uuid.UUID]error
	onCall func()
}

func (s *testNativeGRERecoveryStore) RecoveryBatch(ctx context.Context, _ time.Time, after nativegre.RecoveryCandidate, limit int32) ([]nativegre.RecoveryCandidate, error) {
	if _, ok := ctx.Deadline(); !ok || limit != nativeGREBatchSize {
		return nil, errors.New("unbounded discovery")
	}
	s.after = append(s.after, after)
	index := len(s.after) - 1
	if index >= len(s.pages) {
		return nil, nil
	}
	return s.pages[index], nil
}

func (s *testNativeGRERecoveryStore) RecoverLink(ctx context.Context, id uuid.UUID, now func() time.Time) error {
	s.calls = append(s.calls, id)
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > nativeGRELinkBudget || now().IsZero() {
		return errors.New("unbounded recovery")
	}
	if s.onCall != nil {
		s.onCall()
	}
	return s.issue[id]
}

func TestNativeGRERecoveryWorkerKeepsFailuresAndAdvances(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	candidate := func(n byte) nativegre.RecoveryCandidate {
		return nativegre.RecoveryCandidate{LinkID: uuid.UUID{15: n}, ValidUntil: now}
	}
	first, second, third, fourth, fifth := candidate(1), candidate(2), candidate(3), candidate(4), candidate(5)
	retry := errors.New("agent did not acknowledge cleanup")
	store := &testNativeGRERecoveryStore{
		pages: [][]nativegre.RecoveryCandidate{{first, second, third, fourth}, {fifth}, {first}},
		issue: map[uuid.UUID]error{first.LinkID: retry, second.LinkID: nativegre.ErrLinkBusy},
	}
	w := &nativeGRERecoveryWorker{store: store, now: func() time.Time { return now }}
	job := new(river.Job[nativeGRERecoveryArgs])
	if err := w.Work(t.Context(), job); !errors.Is(err, retry) || errors.Is(err, nativegre.ErrLinkBusy) {
		t.Fatalf("failed and busy results: %v", err)
	}
	store.issue[fifth.LinkID] = nativegre.ErrLinkBusy
	var scan nativeGRERecoveryScan
	if err := w.recoverPage(t.Context(), &scan); err != nil || scan != (nativeGRERecoveryScan{Candidates: 1, Busy: 1}) {
		t.Fatalf("busy page: %+v, %v", scan, err)
	}
	delete(store.issue, first.LinkID)
	if err := w.recoverPage(t.Context(), &scan); err != nil || scan != (nativeGRERecoveryScan{Candidates: 1}) {
		t.Fatalf("next page: %+v, %v", scan, err)
	}
	if got := store.after; !slices.Equal(got, []nativegre.RecoveryCandidate{{}, fourth, {}}) {
		t.Fatalf("fairness cursor: %+v", got)
	}
	if got := store.calls; !slices.Equal(got, []uuid.UUID{first.LinkID, second.LinkID, third.LinkID, fourth.LinkID, fifth.LinkID, first.LinkID}) {
		t.Fatalf("workers called: %v", got)
	}
}

func TestNativeGRERecoveryWorkerStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first, second := uuid.UUID{15: 1}, uuid.UUID{15: 2}
	store := &testNativeGRERecoveryStore{
		pages:  [][]nativegre.RecoveryCandidate{{{LinkID: first}, {LinkID: second}}},
		onCall: cancel,
	}
	w := &nativeGRERecoveryWorker{store: store, now: time.Now}
	if err := w.Work(ctx, new(river.Job[nativeGRERecoveryArgs])); !errors.Is(err, context.Canceled) {
		t.Fatalf("worker did not propagate cancellation: %v", err)
	}
	if !slices.Equal(store.calls, []uuid.UUID{first}) {
		t.Fatalf("called after cancellation: %v", store.calls)
	}
}
