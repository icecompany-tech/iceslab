package contract

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type greGenerationFixture struct{ events *[]string }

func (f greGenerationFixture) ReadGREGeneration(_ context.Context, node uuid.UUID) (wire.GREGeneration, error) {
	*f.events = append(*f.events, "generation:"+node.String())
	return wire.GREGeneration{NodeID: node, Generation: uuid.New()}, nil
}

func TestGREMaterialReadinessTimeStartsAfterBothMTLSGenerations(t *testing.T) {
	cascade, from, to, node := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	var events []string
	readyAt := time.Date(2026, time.December, 18, 12, 0, 1, 0, time.UTC)
	var seenAt time.Time
	source := greMaterialSource{
		transport: greGenerationFixture{events: &events},
		admitted:  func() bool { return true },
		now: func() time.Time {
			events = append(events, "clock")
			return readyAt
		},
		endpoint: func(_ context.Context, _ sqlcgen.DBTX, gotCascade, gotFrom, gotTo, gotNode uuid.UUID, _ int32, _, _ uuid.UUID, at time.Time) (wire.ChainGRETunnel, time.Time, error) {
			if gotCascade != cascade || gotFrom != from || gotTo != to || gotNode != node {
				t.Fatalf("endpoint received wrong topology identity")
			}
			seenAt = at
			return wire.ChainGRETunnel{Iface: "gre-l1"}, readyAt.Add(time.Second), nil
		},
	}
	if _, err := source.ActiveGREMaterial(t.Context(), cascade, from, to, node, 1, readyAt.Add(-time.Second)); err != nil {
		t.Fatalf("active GRE source: %v", err)
	}
	want := []string{"generation:" + from.String(), "generation:" + to.String(), "clock"}
	if !slices.Equal(events, want) || !seenAt.Equal(readyAt) {
		t.Fatalf("readiness timestamp was taken before mTLS: events=%v at=%v", events, seenAt)
	}
}

func TestGREMaterialRejectsLeaseExpiringAtReadinessBoundary(t *testing.T) {
	readyAt := time.Date(2026, time.December, 18, 12, 0, 1, 0, time.UTC)
	source := greMaterialSource{
		transport: greGenerationFixture{events: new([]string)},
		admitted:  func() bool { return true },
		now:       func() time.Time { return readyAt },
		endpoint: func(_ context.Context, _ sqlcgen.DBTX, _, _, _, _ uuid.UUID, _ int32, _, _ uuid.UUID, at time.Time) (wire.ChainGRETunnel, time.Time, error) {
			return wire.ChainGRETunnel{}, at, nil
		},
	}
	if _, err := source.ActiveGREMaterial(t.Context(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), 1, readyAt); err == nil {
		t.Fatal("GRE material with expired readiness lease was accepted")
	}
}

func TestGREMaterialSourceRefusesStoredMaterialBeforeProductionAdmission(t *testing.T) {
	called := false
	source := greMaterialSource{
		transport: greGenerationFixture{events: &[]string{}},
		admitted: func() bool {
			called = true
			return false
		},
	}
	if _, err := source.ActiveGREMaterial(t.Context(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), 1, time.Now()); err == nil {
		t.Fatal("stored GRE material was accepted before production admission")
	}
	if !called {
		t.Fatal("production admission gate was not evaluated")
	}
}
