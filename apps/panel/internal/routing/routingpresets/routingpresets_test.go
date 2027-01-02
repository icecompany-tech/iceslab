package routingpresets_test

import (
	"context"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/routingpresets"
)

type fake struct{ rows []routingpresets.Row }

func (f fake) List(context.Context) ([]routingpresets.Row, error) { return f.rows, nil }

func TestBuiltInsFirstThenTheOperators(t *testing.T) {
	s := routingpresets.New(fake{rows: []routingpresets.Row{
		{ID: "own", Name: "mine", Rules: []byte(`[{"match":["domain:a"],"action":"block","note":"n"}]`)},
		{ID: "bad", Name: "not a list", Rules: []byte(`{"a":1}`)},
	}})
	got, err := s.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 5 || got[0].ID != "proxy-all" || got[1].ID != "ru-split" || got[2].ID != "cn-split" {
		t.Fatalf("order: %+v", got)
	}
	if !got[0].BuiltIn || got[3].BuiltIn {
		t.Error("built-in flag")
	}
	if got[0].Rules == nil || len(got[0].Rules) != 0 {
		t.Error("proxy-all has an empty list of rules, not null")
	}
	if got[1].Rules[1].ID != "ru-split:1" || got[3].Rules[0].ID != "own:0" {
		t.Errorf("rule ids: %+v %+v", got[1].Rules[1], got[3].Rules[0])
	}
	if got[4].Rules == nil || len(got[4].Rules) != 0 {
		t.Errorf("a column that is not a list is no rules: %+v", got[4])
	}
}
