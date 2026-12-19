package hosts_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	delivery "github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/contract"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/views/hosts"
)

type fake struct {
	host    catalog.Host
	node    time.Time
	hidden  map[uuid.UUID]topology.HidingCascade
	users   []uuid.UUID
	fetched map[uuid.UUID]delivery.Fetch
	asked   time.Time
}

func (f *fake) List(context.Context, catalog.HostFilter) ([]catalog.Host, error) {
	return []catalog.Host{f.host}, nil
}

func (f *fake) LinkStamps(context.Context, []uuid.UUID) (map[uuid.UUID]time.Time, error) {
	return map[uuid.UUID]time.Time{f.host.NodeID: f.node}, nil
}

func (f *fake) HiddenNodes(context.Context) (map[uuid.UUID]topology.HidingCascade, error) {
	return f.hidden, nil
}

func (f *fake) OfHosts(context.Context, []subscribers.HostRef) (map[uuid.UUID]subscribers.HostReach, error) {
	return map[uuid.UUID]subscribers.HostReach{f.host.ID: {Squads: 1, Users: len(f.users), ActiveUsers: f.users}}, nil
}

func (f *fake) Of(_ context.Context, _ []uuid.UUID, at time.Time) (map[uuid.UUID]delivery.Fetch, error) {
	f.asked = at
	return f.fetched, nil
}

func newFake() *fake {
	base := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	return &fake{
		host: catalog.Host{
			ID: uuid.New(), NodeID: uuid.New(),
			LinkChangedAt: base, BindingLinkChanged: base, ProfileLinkChanged: base,
		},
		node: base,
	}
}

// The link changed when the newest of host, binding, profile and node changed, cut to
// the millisecond the old backend keeps: the fetches are asked after that moment.
func TestTheNewestStampInMillisecondsIsTheChange(t *testing.T) {
	f := newFake()
	f.node = f.host.LinkChangedAt.Add(2*time.Second + 345678*time.Nanosecond)
	got, err := hosts.New(f, f, f, f, f).Freshness(context.Background(), f.host.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := "2026-11-01T10:00:02.000Z"; got.ConfigChangedAt != want {
		t.Fatalf("changed at %s, want %s", got.ConfigChangedAt, want)
	}
	if !f.asked.Equal(f.node.Truncate(time.Millisecond)) {
		t.Fatalf("fetches asked after %s", f.asked)
	}
}

func TestFreshnessCountsEachSubscriberOnce(t *testing.T) {
	f := newFake()
	fresh, old, never := uuid.New(), uuid.New(), uuid.New()
	f.users = []uuid.UUID{fresh, old, never}
	f.fetched = map[uuid.UUID]delivery.Fetch{fresh: {After: true, Ever: true}, old: {Ever: true}}
	got, err := hosts.New(f, f, f, f, f).Freshness(context.Background(), f.host.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Total != 3 || got.Current != 1 || got.Stale != 2 || got.NeverFetched != 1 || got.RetentionDays != 90 {
		t.Fatalf("got %+v", got)
	}
}

func TestAHostOnAHiddenNodeNamesItsCascade(t *testing.T) {
	f := newFake()
	cascade := uuid.New()
	f.hidden = map[uuid.UUID]topology.HidingCascade{f.host.NodeID: {CascadeID: cascade, CascadeName: "Север"}}
	got, err := hosts.New(f, f, f, f, f).Get(context.Background(), f.host.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.HiddenByCascade == nil || got.HiddenByCascade.CascadeID != cascade || got.HiddenByCascade.CascadeName != "Север" {
		t.Fatalf("hidden by %+v", got.HiddenByCascade)
	}
	if got.Reach != nil {
		t.Fatal("one host is given without its reach")
	}
}
