package mirror_test

import (
	"strings"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func TestTopNUsesGrantedNodesAndKeepsAllBindingsBeforeRendezvous(t *testing.T) {
	image := directFixture()
	grant := image.Squads[0].HostGrant
	grant.ProfileIDs = []string{"p", "q"}
	grant.HostIDs = []string{"h1", "h2", "h3", "h4", "h5", "h6"}
	image.Users[0].SquadIDs = []string{"one"}
	image.DirectSettings = &snapshot.DirectSettings{}
	host := func(id, binding, profile, node, region, domain string, weight int) snapshot.DirectHost {
		return snapshot.DirectHost{
			ID: id, BindingID: binding, ProfileID: profile, NodeID: node, RegionCode: region, Weight: weight, Kind: "vless",
			Link: render.RealityLink{Host: domain, Port: 443, Name: id, SecurityLayer: "none"},
		}
	}
	stale := host("h6", "b6", "p", "stale", "NL", "stale.test", 500)
	stale.UnreachableSince = new(at.Add(-90 * time.Second))
	image.DirectHosts = []snapshot.DirectHost{
		host("forbidden", "b0", "p", "denied", "NL", "forbidden.test", 500),
		stale,
		host("h1", "b1", "p", "older", "RU", "first.test", 1),
		host("h2", "b2", "p", "matching", "NL", "second.test", 1000000),
		host("h3", "b3", "q", "matching", "NL", "third.test", 1000000),
		host("h4", "b4", "p", "other", "NL", "fourth.test", 1),
		host("h5", "b5", "p", "legacy", "", "legacy.test", 1),
	}
	m := mirror.New(kernel.FixedClock(at))
	if err := m.Apply("topn-lab", image, nil); err != nil {
		t.Fatal(err)
	}
	fetch := func(limit int, country string) string {
		t.Helper()
		p, err := m.Prepare(testToken, mirror.ClientRequest{Format: "raw", TopN: limit, ClientCountry: country})
		if err != nil {
			t.Fatal(err)
		}
		out, err := p.Render(at)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	known := fetch(1, "NL")
	if strings.Count(known, "vless://") != 2 || !strings.Contains(known, "@second.test:443") ||
		!strings.Contains(known, "@third.test:443") {
		t.Fatal("topN did not preserve both bindings of the first granted matching node")
	}
	unknown := fetch(1, "")
	if strings.Count(unknown, "vless://") != 1 || !strings.Contains(unknown, "@first.test:443") {
		t.Fatal("unknown country should choose the first candidate before rendezvous")
	}
	full := fetch(0, "NL")
	if strings.Count(full, "vless://") != 5 || strings.Contains(full, "forbidden.test") || strings.Contains(full, "stale.test") {
		t.Fatal("unlimited request changed the granted and live catalog")
	}
	if fetch(32, "NL") != full {
		t.Fatal("topN covering all nodes changed rendezvous or profile order")
	}
	for i := range image.DirectHosts {
		image.DirectHosts[i].RegionCode = ""
	}
	if err := m.Apply("older-snapshot", image, nil); err != nil {
		t.Fatal(err)
	}
	if fetch(1, "NL") != unknown || fetch(0, "") != full {
		t.Fatal("legacy snapshot without regions did not keep stable fallback and default rendering")
	}
}
