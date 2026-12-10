package mirror

import (
	"errors"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

func TestPageSettingsWithoutSubscriberArePinnedAndExpire(t *testing.T) {
	clock := &retentionClock{now: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)}
	m := New(clock)
	if public, page, err := m.PageSettings(); public != nil || page != nil || !errors.Is(err, ErrCatalogUnavailable) {
		t.Fatal("an empty mirror reported page settings")
	}
	if err := m.Apply("legacy", snapshot.Snapshot{}, nil); err != nil {
		t.Fatal(err)
	}
	if public, page, err := m.PageSettings(); public != nil || page != nil || err != nil {
		t.Fatal("legacy optional projections looked like new defaults or an unavailable mirror")
	}

	image := snapshot.Snapshot{
		Users: []contract.UserRecord{{TokenSHA256: "synthetic-token-hash"}},
		DirectSettings: &snapshot.DirectSettings{
			Public: &snapshot.PublicSettings{ProfileTitle: new("fixture title")},
			Page: &snapshot.PageSettings{
				AppIDs:    new([]string{"wgQuick"}),
				DeadTexts: &snapshot.PageDeadTexts{Expired: &snapshot.PageLocalizedText{EN: "fixture text"}},
			},
		},
	}
	if err := m.Apply("current", image, nil); err != nil {
		t.Fatal(err)
	}
	image.DirectSettings.Page.DeadTexts.Expired.EN = "caller modified source"
	public, page, err := m.PageSettings()
	if err != nil || public == nil || page == nil || *public.ProfileTitle != "fixture title" || page.DeadTexts.Expired.EN != "fixture text" {
		t.Fatal("common metadata did not come from the pinned snapshot")
	}
	*public.ProfileTitle = "modified copy"
	(*page.AppIDs)[0] = "modified copy"
	page.DeadTexts.Expired.EN = "modified copy"
	public, page, err = m.PageSettings()
	if err != nil || *public.ProfileTitle != "fixture title" || (*page.AppIDs)[0] != "wgQuick" || page.DeadTexts.Expired.EN != "fixture text" {
		t.Fatal("mutating common copies affected the held mirror")
	}

	sub, ok := m.Lookup("synthetic-token-hash")
	if !ok {
		t.Fatal("synthetic subscriber not found")
	}
	subscriberPage := sub.PageSettings()
	subscriberPage.DeadTexts.Expired.EN = "edited subscriber copy"
	if sub.PageSettings().DeadTexts.Expired.EN != "fixture text" {
		t.Fatal("subscriber-owned page settings copy is not independent")
	}
	clock.now = clock.now.Add(retention)
	if public, page, err := m.PageSettings(); public != nil || page != nil || !errors.Is(err, ErrCatalogUnavailable) {
		t.Fatal("expired snapshot exposed shared page settings")
	}
}
