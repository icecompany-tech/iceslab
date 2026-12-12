package geosets

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
)

type manifestSetsStub struct {
	sets  []routing.GeoSet
	files map[string][]routing.GeoFile
}

func (s manifestSetsStub) List(context.Context) ([]routing.GeoSet, error) { return s.sets, nil }
func (s manifestSetsStub) ByNames(context.Context, []string) ([]routing.GeoSet, error) {
	return s.sets, nil
}
func (s manifestSetsStub) Get(context.Context, uuid.UUID) (routing.GeoSet, bool, error) {
	return routing.GeoSet{}, false, nil
}
func (s manifestSetsStub) FilesOf(_ context.Context, set routing.GeoSet, _ routing.VersionRef, tags []string) ([]routing.GeoFile, error) {
	out := append([]routing.GeoFile(nil), s.files[set.Name]...)
	for _, tag := range tags {
		for _, file := range out {
			if file.Name == routing.ChainRuleSetFileName(set.Name, tag) {
				return out, nil
			}
		}
	}
	return out, nil
}
func (s manifestSetsStub) Versions(context.Context, []uuid.UUID) (map[uuid.UUID]routing.VersionRef, error) {
	return map[uuid.UUID]routing.VersionRef{}, nil
}

func TestNodeGeoManifestRejectsMissingVersionAndChainTag(t *testing.T) {
	node := uuid.New()
	setID := uuid.New()
	ref := routing.ParseGeoRef("geosite:google", "domain")
	uses := Uses{u: uses{sites: []site{{ref: *ref, owner: Use{Kind: "route-policy"}, nodes: []uuid.UUID{node}}}, exits: map[uuid.UUID]bool{}}}
	base := routing.GeoSet{ID: setID, Name: "google", SourceType: "rule-list", Current: nil}
	v := New(manifestSetsStub{sets: []routing.GeoSet{base}}, nil, nil, nil, nil)
	if _, err := v.NodeGeoManifest(t.Context(), node, uses); err == nil {
		t.Fatal("missing version accepted")
	}
	legacy, err := v.NodeGeo(t.Context(), node, uses)
	if err != nil || legacy == nil || len(legacy.Files) != 0 {
		t.Fatalf("legacy NodeGeo changed for missing version: %+v, err=%v", legacy, err)
	}
	base.Current = &routing.GeoVersion{Version: "v1", Sha256: strings.Repeat("a", 64), SizeBytes: 1}
	v = New(manifestSetsStub{sets: []routing.GeoSet{base}, files: map[string][]routing.GeoFile{
		"google": {{Name: "iceslab-google.dat", Sha256: strings.Repeat("a", 64), Size: 1, Reader: "xray"}},
	}}, nil, nil, nil, nil)
	if _, err := v.NodeGeoManifest(t.Context(), node, uses); err == nil {
		t.Fatal("missing chain tag accepted")
	}
	legacy, err = v.NodeGeo(t.Context(), node, uses)
	if err != nil || legacy == nil || len(legacy.Files) != 1 {
		t.Fatalf("legacy NodeGeo changed for missing chain tag: %+v, err=%v", legacy, err)
	}
}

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
