package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/nativegre"
)

type awgPeerSweepTestStore struct {
	pages    map[uuid.UUID][]uuid.UUID
	after    []uuid.UUID
	calls    []uuid.UUID
	checkErr map[uuid.UUID]error
	onCheck  func()
}

func (s *awgPeerSweepTestStore) ListActiveAWG(ctx context.Context, after uuid.UUID, limit int32) ([]uuid.UUID, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit != awgPeerBatchSize {
		return nil, errors.New("unexpected AWG peer page size")
	}
	s.after = append(s.after, after)
	return append([]uuid.UUID(nil), s.pages[after]...), nil
}

func (s *awgPeerSweepTestStore) CheckActiveAWG(ctx context.Context, link uuid.UUID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.calls = append(s.calls, link)
	if s.onCheck != nil {
		s.onCheck()
	}
	return s.checkErr[link]
}

func TestAWGPeerSweepAdvancesFullPageAndResetsAfterPartialPage(t *testing.T) {
	full := awgPeerIDs(awgPeerBatchSize)
	partial := awgPeerIDs(3)
	store := &awgPeerSweepTestStore{pages: map[uuid.UUID][]uuid.UUID{
		uuid.Nil:          full,
		full[len(full)-1]: partial,
	}}
	sweep := &awgPeerSweep{store: store}

	if err := sweep.run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if sweep.after != full[len(full)-1] {
		t.Fatalf("full page cursor = %s, want %s", sweep.after, full[len(full)-1])
	}
	if len(store.calls) != len(full) {
		t.Fatalf("checked %d links on full page, want %d", len(store.calls), len(full))
	}

	if err := sweep.run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if sweep.after != uuid.Nil {
		t.Fatalf("partial page cursor = %s, want nil", sweep.after)
	}
	if got := store.after; len(got) != 2 || got[0] != uuid.Nil || got[1] != full[len(full)-1] {
		t.Fatalf("list cursors = %v", got)
	}
}

func TestAWGPeerSweepContinuesAfterLinkErrorsAndRedactsDetails(t *testing.T) {
	links := awgPeerIDs(4)
	privateDetail := "raw-private-awg-secret"
	store := &awgPeerSweepTestStore{
		pages:    map[uuid.UUID][]uuid.UUID{uuid.Nil: links},
		checkErr: map[uuid.UUID]error{links[1]: nativegre.ErrLinkBusy, links[2]: errors.New(privateDetail)},
	}
	sweep := &awgPeerSweep{store: store}

	err := sweep.run(t.Context())
	if err == nil {
		t.Fatal("link failure was silently accepted")
	}
	if strings.Contains(err.Error(), privateDetail) {
		t.Fatalf("raw link error leaked: %q", err)
	}
	if len(store.calls) != len(links) {
		t.Fatalf("checked %d links after failures, want %d", len(store.calls), len(links))
	}
	if sweep.after != uuid.Nil {
		t.Fatalf("partial page cursor = %s, want nil", sweep.after)
	}
}

func TestAWGPeerSweepStopsBeforeNextLinkOnCancellation(t *testing.T) {
	links := awgPeerIDs(3)
	ctx, cancel := context.WithCancel(t.Context())
	store := &awgPeerSweepTestStore{pages: map[uuid.UUID][]uuid.UUID{uuid.Nil: links}}
	store.onCheck = cancel
	sweep := &awgPeerSweep{store: store}

	err := sweep.run(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("sweep error = %v, want context canceled", err)
	}
	if len(store.calls) != 1 || store.calls[0] != links[0] {
		t.Fatalf("checked after cancellation: %v", store.calls)
	}
}

func awgPeerIDs(n int) []uuid.UUID {
	ids := make([]uuid.UUID, n)
	for i := range ids {
		ids[i] = uuid.UUID{15: byte(i + 1)}
	}
	return ids
}
