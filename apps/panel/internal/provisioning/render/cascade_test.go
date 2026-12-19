package render

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/cascadeconfig"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/chainconfig"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
)

// Бк-175: the hop path read the route policies with no order (cascade.service.ts:3197),
// and the entry's rules are drawn in the order they come. Rows in another order drew
// the same cascade another way, and its sha differed from the last push. On Go the
// policies are drawn by ordinal whatever order the rows come in.
func TestTheHopPathDrawsPoliciesByOrdinalWhateverTheRowOrder(t *testing.T) {
	one := routing.RoutePolicy{ID: uuid.New(), Ordinal: 1, BlockDomains: []string{"geosite:ads"}}
	two := routing.RoutePolicy{ID: uuid.New(), Ordinal: 2, DirectDomains: []string{"ext:mine:ru", "10.0.0.0/8"}}
	hops := []cascadeconfig.HopInput{{NodeID: "a", Position: 0, NodeHost: "198.51.100.1"}, {NodeID: "b", Position: 1, NodeHost: "198.51.100.2"}}
	creds := []chainconfig.LinkCred{{Protocol: "vless", Port: 24000, UUID: "u-1"}}
	render := func(list []routing.RoutePolicy) string {
		configs, err := cascadeconfig.ChainConfigs(hops, creds, policiesByOrdinal(list))
		if err != nil {
			t.Fatal(err)
		}
		blob, err := json.Marshal(configs)
		if err != nil {
			t.Fatal(err)
		}
		return string(blob)
	}
	if render([]routing.RoutePolicy{one, two}) != render([]routing.RoutePolicy{two, one}) {
		t.Fatal("rows in another order drew the cascade another way")
	}
	got := policiesByOrdinal([]routing.RoutePolicy{two, one})
	want := []cascadeconfig.Policy{
		{Ordinal: 1, DirectDomains: []string{}, BlockDomains: []string{"geosite:ads"}},
		{Ordinal: 2, DirectDomains: []string{"ext:iceslab-mine.dat:ru", "10.0.0.0/8"}, BlockDomains: []string{}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("by ordinal, spelled for xray: %+v", got)
	}
	// The defect itself: the builder draws in the order it is given.
	raw := func(list []routing.RoutePolicy) string {
		var ps []cascadeconfig.Policy
		for _, p := range list {
			ps = append(ps, cascadeconfig.Policy{Ordinal: int(p.Ordinal), DirectDomains: p.DirectDomains, BlockDomains: p.BlockDomains})
		}
		configs, _ := cascadeconfig.ChainConfigs(hops, creds, ps)
		blob, _ := json.Marshal(configs)
		return string(blob)
	}
	if raw([]routing.RoutePolicy{one, two}) == raw([]routing.RoutePolicy{two, one}) {
		t.Fatal("the builder no longer depends on the order: the test proves nothing")
	}
}
