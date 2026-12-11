package observations

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type effectDisabler struct {
	ids []uuid.UUID
	err error
}

func (d *effectDisabler) ApplyObservationDisable(context.Context, pgx.Tx, uuid.UUID) (bool, error) {
	if d.err != nil {
		return false, d.err
	}
	return true, false
}

func TestApplyEffectsReturnsTypedNotifyAndSortedDisable(t *testing.T) {
	a := uuid.MustParse("00000000-0000-4000-8000-000000000002")
	b := uuid.MustParse("00000000-0000-4000-8000-000000000001")
	d := &effectDisabler{}
	got, err := ApplyEffects(t.Context(), nil, ProcessResult{Decisions: map[uuid.UUID]Decision{
		a: {ShouldAnnotate: true, ShouldDisable: true},
		b: {ShouldAnnotate: true},
	}}, d)
	if err != nil || len(got.Disabled) != 1 || got.Disabled[0] != a || len(got.Notify) != 1 || got.Notify[0] != b {
		t.Fatalf("unexpected effects: %#v, %v", got, err)
	}
}

func TestApplyEffectsRequiresDisablerAndPropagatesFailure(t *testing.T) {
	id := uuid.New()
	if _, err := ApplyEffects(t.Context(), nil, ProcessResult{Decisions: map[uuid.UUID]Decision{id: {ShouldAnnotate: true, ShouldDisable: true}}}, nil); err == nil {
		t.Fatal("missing disabler accepted")
	}
	d := &effectDisabler{err: errors.New("rollback")}
	if _, err := ApplyEffects(t.Context(), nil, ProcessResult{Decisions: map[uuid.UUID]Decision{id: {ShouldAnnotate: true, ShouldDisable: true}}}, d); err == nil || !errors.Is(err, d.err) {
		t.Fatalf("disable error not propagated: %v", err)
	}
}
