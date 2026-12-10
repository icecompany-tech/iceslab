package squads_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/squads"
)

type fake struct{ rel squads.Relations }

func (f fake) Squads(context.Context) ([]squads.Row, error) { return nil, nil }

func (f fake) SquadByID(_ context.Context, id uuid.UUID) (squads.Row, error) {
	if id == missing {
		return squads.Row{}, squads.ErrNoRow
	}
	return squads.Row{ID: id, Name: "s"}, nil
}

func (f fake) Relations(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]squads.Relations, error) {
	return map[uuid.UUID]squads.Relations{ids[0]: f.rel}, nil
}

// pools is Topology's answer.
type pools map[uuid.UUID][]uuid.UUID

func (p pools) DirectionPools(_ context.Context, ids []uuid.UUID) (map[uuid.UUID][]uuid.UUID, error) {
	out := map[uuid.UUID][]uuid.UUID{}
	for _, id := range ids {
		out[id] = p[id]
	}
	return out, nil
}

var missing = uuid.MustParse("abababab-2222-4222-8222-222222222222")

func TestExitListByCascade(t *testing.T) {
	c1, c2, c3 := uuid.New(), uuid.New(), uuid.New()
	d1, n1, n2, legacy := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	s := squads.New(fake{rel: squads.Relations{
		Exits: []squads.ExitRow{
			{CascadeID: c1, DirectionID: &d1},
			// A cascade stored as hops only names the node itself.
			{CascadeID: c2, ExitNodeID: &legacy},
		},
		Off: []uuid.UUID{c3},
	}}, pools{d1: {n1, n2}})
	got, err := s.Get(context.Background(), uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	if len(got.ExitACL) != 3 {
		t.Fatalf("one entry per cascade: %+v", got.ExitACL)
	}
	if e := got.ExitACL[0]; e.CascadeID != c1 || len(e.DirectionIDs) != 1 || len(e.ExitNodeIDs) != 2 {
		t.Errorf("the direction once, its pool from Topology whole: %+v", e)
	}
	if e := got.ExitACL[1]; e.CascadeID != c2 || len(e.DirectionIDs) != 0 || len(e.ExitNodeIDs) != 1 || e.ExitNodeIDs[0] != legacy {
		t.Errorf("legacy row: %+v", e)
	}
	if e := got.ExitACL[2]; e.CascadeID != c3 || e.DirectionIDs == nil || e.ExitNodeIDs == nil || len(e.DirectionIDs)+len(e.ExitNodeIDs) != 0 {
		t.Errorf("off is an entry with two empty lists, not null: %+v", e)
	}
}

func TestOffWinsOverAnExitRow(t *testing.T) {
	c, n := uuid.New(), uuid.New()
	s := squads.New(fake{rel: squads.Relations{
		Exits: []squads.ExitRow{{CascadeID: c, ExitNodeID: &n}},
		Off:   []uuid.UUID{c},
	}}, pools{})
	got, err := s.Get(context.Background(), uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	if len(got.ExitACL) != 1 || len(got.ExitACL[0].ExitNodeIDs) != 0 {
		t.Errorf("less access wins: %+v", got.ExitACL)
	}
}

func TestEmptyListsAreLists(t *testing.T) {
	got, err := squads.New(fake{}, pools{}).Get(context.Background(), uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	if got.ProfileIDs == nil || got.HostIDs == nil || got.PolicyIDs == nil || got.ExitACL == nil {
		t.Errorf("null where the old backend answers []: %+v", got)
	}
}

func TestEmptyRegistry(t *testing.T) {
	got, err := squads.New(fake{}, nil).List(context.Background())
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty squad registry: %#v, %v", got, err)
	}
}

func TestSquadIDOverHTTP(t *testing.T) {
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("test", "1"))
	squads.Register(api, squads.New(fake{}, pools{}))
	for _, tc := range []struct {
		id      string
		status  int
		code    string
		message string
	}{
		{"00000000-0000-0000-0000-000000000001", http.StatusOK, "", ""},
		{"ABABABAB-2222-4222-8222-222222222222", http.StatusNotFound, "NOT_FOUND", "Squad ABABABAB-2222-4222-8222-222222222222 not found"},
		{"invalid", http.StatusBadRequest, "VALIDATION_ERROR", "Invalid input"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/squads/"+tc.id, nil))
			var got struct{ ID, Error, Message string }
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if w.Code != tc.status || got.Error != tc.code || got.Message != tc.message || (w.Code == http.StatusOK && got.ID != tc.id) {
				t.Errorf("status %d, response %+v", w.Code, got)
			}
		})
	}
}

func TestAnIDOfNothing(t *testing.T) {
	_, err := squads.New(fake{}, pools{}).Get(context.Background(), missing)
	var r *kernel.Refusal
	if !errors.As(err, &r) || r.Code != squads.CodeNotFound || r.Message != "Squad "+missing.String()+" not found" {
		t.Errorf("want the old refusal word for word, got %v", err)
	}
}
