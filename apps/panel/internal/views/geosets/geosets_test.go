package geosets

import (
	"testing"

	"github.com/google/uuid"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
)

// A node that has not reported misses everything; one that has misses what it
// does not show with the same sha.
func TestMissingIsByFact(t *testing.T) {
	wanted := []routing.GeoFile{{Name: "geosite.dat", Sha256: "a"}, {Name: "iceslab-geosite.google.json", Sha256: "b"}}
	if got := missing(wanted, nil); len(got) != 2 {
		t.Fatalf("no report: %v", got)
	}
	fact := &fleet.GeoFact{Files: []fleet.GeoFile{{Name: "geosite.dat", Sha256: "a"}, {Name: "iceslab-geosite.google.json", Sha256: "old"}}}
	if got := missing(wanted, fact); len(got) != 1 || got[0] != "iceslab-geosite.google.json" {
		t.Fatalf("reported: %v", got)
	}
}

// The chain reads a node's route policies everywhere, its node policy only at a
// cascade exit; tags lower case, once, sorted.
func TestTheChainReadsNodePoliciesOnlyAtAnExit(t *testing.T) {
	entry, exit := uuid.New(), uuid.New()
	ref := func(tag string) routing.GeoRef { return *routing.ParseGeoRef("geosite:"+tag, "domain") }
	u := uses{exits: map[uuid.UUID]bool{exit: true}, sites: []site{
		{ref: ref("Google"), owner: Use{Kind: "route-policy"}, nodes: []uuid.UUID{entry}},
		{ref: ref("ads"), owner: Use{Kind: "node-policy"}, nodes: []uuid.UUID{entry, exit}},
		{ref: ref("google"), owner: Use{Kind: "route-policy"}, nodes: []uuid.UUID{entry}},
		{ref: ref("cn"), owner: Use{Kind: "node-dns"}, nodes: []uuid.UUID{exit}},
	}}
	if got := u.chainTags(entry, "geosite"); len(got) != 1 || got[0] != "google" {
		t.Fatalf("entry: %v", got)
	}
	if got := u.chainTags(exit, "geosite"); len(got) != 1 || got[0] != "ads" {
		t.Fatalf("exit: %v", got)
	}
}
