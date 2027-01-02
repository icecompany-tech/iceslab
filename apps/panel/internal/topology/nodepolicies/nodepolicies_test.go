package nodepolicies_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/nodepolicies"
)

type fake struct{ rules []nodepolicies.RuleRow }

func (f fake) Policies(context.Context) ([]nodepolicies.Row, error) {
	return []nodepolicies.Row{{ID: policyID, Name: "p"}}, nil
}

func (f fake) PolicyByID(_ context.Context, id uuid.UUID) (nodepolicies.Row, error) {
	if id != policyID {
		return nodepolicies.Row{}, nodepolicies.ErrNoRow
	}
	return nodepolicies.Row{ID: policyID, Name: "p"}, nil
}

func (f fake) Rules(context.Context, []uuid.UUID) ([]nodepolicies.RuleRow, error) {
	return f.rules, nil
}

func (f fake) NodeCounts(context.Context, []uuid.UUID) (map[uuid.UUID]int64, error) {
	return map[uuid.UUID]int64{policyID: 3}, nil
}

var policyID = uuid.MustParse("11111111-1111-4111-8111-111111111111")

func rule(position int32, enabled bool, match nodepolicies.Match) nodepolicies.RuleRow {
	if match.Domain == nil {
		match.Domain = []string{}
	}
	if match.IP == nil {
		match.IP = []string{}
	}
	if match.Protocol == nil {
		match.Protocol = []string{}
	}
	return nodepolicies.RuleRow{
		PolicyID: policyID,
		Rule:     nodepolicies.Rule{ID: uuid.New(), Position: position, Enabled: enabled, Match: match, Action: nodepolicies.Action{Kind: "block"}},
	}
}

func text(s string) *string { return &s }

func TestShadowsOnlyWhatIsProvablySwallowed(t *testing.T) {
	broad := rule(0, true, nodepolicies.Match{Domain: []string{"a", "b"}})
	narrow := rule(1, true, nodepolicies.Match{Domain: []string{"a"}})
	wider := rule(2, true, nodepolicies.Match{Domain: []string{"a", "c"}})
	anyDomain := rule(3, true, nodepolicies.Match{})
	off := rule(4, false, nodepolicies.Match{Domain: []string{"a"}})
	tcp := rule(5, true, nodepolicies.Match{Domain: []string{"z"}, Network: text("tcp,udp")})
	onlyTCP := rule(6, true, nodepolicies.Match{Domain: []string{"z"}, Network: text("tcp")})

	s := nodepolicies.New(fake{rules: []nodepolicies.RuleRow{broad, narrow, wider, anyDomain, off, tcp, onlyTCP}})
	p, err := s.Get(context.Background(), policyID)
	if err != nil {
		t.Fatal(err)
	}
	if p.NodeCount != 3 {
		t.Errorf("node count %d", p.NodeCount)
	}
	shadowedBy := func(i int) *nodepolicies.Shadow { return p.Rules[i].ShadowedBy }
	if shadowedBy(0) != nil {
		t.Error("the first rule has nothing before it")
	}
	if s := shadowedBy(1); s == nil || s.Position != 0 {
		t.Errorf("a subset is swallowed by the rule that lists it: %+v", s)
	}
	if shadowedBy(2) != nil {
		t.Error("a rule with an entry the earlier one lacks can still fire")
	}
	if shadowedBy(3) != nil {
		t.Error("an empty list is broader than any list before it")
	}
	if shadowedBy(4) != nil {
		t.Error("a rule switched off is not called dead")
	}
	if s := shadowedBy(5); s == nil || s.Position != 3 {
		t.Errorf("the rule on anything swallows what follows: %+v", s)
	}
	if s := shadowedBy(6); s == nil || s.Position != 3 {
		t.Errorf("first swallower is named, not the closest: %+v", s)
	}
}

func TestDirectionLabel(t *testing.T) {
	tag := int32(7)
	country := "de"
	withCountry := rule(0, true, nodepolicies.Match{})
	withCountry.DirectionTag, withCountry.DirectionCountry = &tag, &country
	withoutCountry := rule(1, true, nodepolicies.Match{})
	withoutCountry.DirectionTag = &tag
	none := rule(2, true, nodepolicies.Match{})
	empty := rule(3, true, nodepolicies.Match{})
	empty.DirectionTag, empty.DirectionCountry = &tag, text("")

	s := nodepolicies.New(fake{rules: []nodepolicies.RuleRow{withCountry, withoutCountry, none, empty}})
	p, err := s.Get(context.Background(), policyID)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Rules[0].Action.DirectionLabel; got == nil || *got != "DE" {
		t.Errorf("country upper case: %v", got)
	}
	if got := p.Rules[1].Action.DirectionLabel; got == nil || *got != "direction 7" {
		t.Errorf("no country: %v", got)
	}
	if got := p.Rules[3].Action.DirectionLabel; got == nil || *got != "" {
		t.Errorf("stored empty country must keep the empty label: %v", got)
	}
	if p.Rules[2].Action.DirectionLabel != nil {
		t.Error("no direction, no label")
	}
}

func TestAnIDOfNothing(t *testing.T) {
	_, err := nodepolicies.New(fake{}).Get(context.Background(), uuid.New())
	var r *kernel.Refusal
	if !errors.As(err, &r) || r.Code != nodepolicies.CodeNotFound || r.Message == "" {
		t.Errorf("want the refusal NOT_FOUND with its words, got %v", err)
	}
}
