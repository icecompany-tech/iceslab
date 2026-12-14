package statspoll

import (
	"github.com/google/uuid"
	"testing"
)

func TestMTProtoTotalsOnMixedNode(t *testing.T) {
	for _, tagged := range []bool{false, true} {
		var state *State
		claim := Claim{}
		for i, step := range []struct {
			in, out int64
			missing bool
			want    pair
		}{
			{100, 200, false, pair{3, 5}}, // first sample establishes the mtg baseline
			{100, 200, false, pair{3, 5}},
			{0, 0, true, pair{3, 5}},
			{110, 230, false, pair{13, 35}},
			{1, 2, false, pair{3, 5}}, // process restarted
			{4, 9, false, pair{6, 12}},
		} {
			s := Sample{Cores: []Core{
				{Protocol: "mtproto", Engine: "mtproto", BytesIn: step.in, BytesOut: step.out, Cumulative: tagged, NoData: step.missing},
				{Protocol: "hysteria", Engine: "hysteria", BytesIn: 3, BytesOut: 5},
			}}
			claim.Token = uuid.New()
			prev, next := nextState(claim, s, state)
			if got, err := s.node(prev, next, pair{}); err != nil || got != step.want {
				t.Fatalf("tagged=%t step=%d: got %v err=%v want %v", tagged, i, got, err, step.want)
			}
			state = next
			claim.Previous = &state.id
		}
	}
}
