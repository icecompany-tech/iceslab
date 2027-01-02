package mirror_test

import (
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func TestSubscriberPublicSettingsAreIndependentCopies(t *testing.T) {
	s := directFixture()
	m := mirror.New(kernel.FixedClock(at))
	s.DirectSettings = &snapshot.DirectSettings{}
	if err := m.Apply("legacy-no-public", s, nil); err != nil {
		t.Fatal(err)
	}
	hash := s.Users[0].TokenSHA256
	prior, ok := m.Lookup(hash)
	if !ok || prior.PublicSettings() != nil {
		t.Fatal("an older snapshot cannot supply public settings")
	}

	source := &snapshot.PublicSettings{ProfileTitle: new("Saved title"), BrandName: "Saved brand"}
	s.DirectSettings.Public = source
	if err := m.Apply("public-settings", s, nil); err != nil {
		t.Fatal(err)
	}
	*source.ProfileTitle, source.BrandName = "source mutated", "source mutated"
	sub, ok := m.Lookup(hash)
	if !ok {
		t.Fatal("fixture subscriber missing")
	}
	first := sub.PublicSettings()
	if first == nil || first.ProfileTitle == nil || *first.ProfileTitle != "Saved title" || first.BrandName != "Saved brand" {
		t.Fatal("source mutated the mirror catalog")
	}
	*first.ProfileTitle, first.BrandName = "caller mutated", "caller mutated"
	second := sub.PublicSettings()
	if second == nil || second.ProfileTitle == nil || *second.ProfileTitle != "Saved title" || second.BrandName != "Saved brand" {
		t.Fatal("a reader mutated the pinned catalog")
	}
	if prior.PublicSettings() != nil {
		t.Fatal("a later update changed an earlier lookup")
	}
}
