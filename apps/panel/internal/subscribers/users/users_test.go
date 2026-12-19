package users

import (
	"context"
	"encoding/json"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	metering "github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract"
)

type fake struct {
	row       Row
	days      []metering.UsageDay
	asked     [2]string
	nodes     []fleet.LiveNode
	lingering map[uuid.UUID]fleet.Lingering
}

func (f *fake) page(context.Context, Filter) ([]Row, int, error) { return []Row{f.row}, 1, nil }
func (f *fake) where(context.Context, Where) ([]Row, error)      { return []Row{f.row}, nil }
func (f *fake) groups(context.Context, []uuid.UUID) (map[uuid.UUID][]uuid.UUID, error) {
	return map[uuid.UUID][]uuid.UUID{}, nil
}
func (f *fake) tags(context.Context) ([]string, error) { return nil, nil }
func (f *fake) Names(context.Context, []uuid.UUID) (map[uuid.UUID]string, error) {
	return map[uuid.UUID]string{}, nil
}
func (f *fake) Of(context.Context, []uuid.UUID) (map[uuid.UUID]metering.Traffic, error) {
	return map[uuid.UUID]metering.Traffic{}, nil
}
func (f *fake) LiveNodes(context.Context) ([]fleet.LiveNode, error) { return f.nodes, nil }
func (f *fake) Lingering(context.Context, []uuid.UUID) (map[uuid.UUID]fleet.Lingering, error) {
	return f.lingering, nil
}
func (f *fake) Days(_ context.Context, _ uuid.UUID, start, end string) ([]metering.UsageDay, error) {
	f.asked = [2]string{start, end}
	return f.days, nil
}

var now = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func reader(f *fake) *HTTPReader { return New(f, f, f, f, f, kernel.FixedClock(now)) }

// The default window is the 30 days up to now, both ends as dates: a row on the
// first day counts, as Prisma compares a date column by its date.
func TestTheDefaultUsageWindowIsThirtyDays(t *testing.T) {
	f := &fake{row: Row{ID: uuid.New()}}
	got, err := reader(f).Usage(context.Background(), f.row.ID, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if got.Start != "2026-11-02" || got.End != "2026-12-01" || f.asked != [2]string{"2026-11-02", "2026-12-01"} {
		t.Fatalf("window %s..%s, asked %v", got.Start, got.End, f.asked)
	}
}

// One number per day unless asked by node; bytes as strings, past 2^53 too.
func TestUsageFoldsNodesIntoTheDay(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	f := &fake{row: Row{ID: uuid.New()}, days: []metering.UsageDay{
		{Day: "2026-11-20", NodeID: a, BytesIn: 1 << 60, BytesOut: 1},
		{Day: "2026-11-20", NodeID: b, BytesIn: 1, BytesOut: 2},
		{Day: "2026-11-21", NodeID: a, BytesIn: 5, BytesOut: 5},
	}}
	got, _ := reader(f).Usage(context.Background(), f.row.ID, "", "", false)
	if len(got.Days) != 2 || got.Days[0].BytesIn != "1152921504606846977" || got.Days[0].NodeID != nil || got.TotalBytesOut != "8" {
		t.Fatalf("got %+v", got)
	}
	byNode, _ := reader(f).Usage(context.Background(), f.row.ID, "", "", true)
	if len(byNode.Days) != 3 || byNode.Days[1].NodeID == nil || *byNode.Days[1].NodeID != b {
		t.Fatalf("by node %+v", byNode)
	}
}

// A user lingers where xray still holds their id or their door login; a node that
// did not say is not "nobody", it is left out.
func TestLingeringIsByIDOrLogin(t *testing.T) {
	n1, n2, n3 := uuid.New(), uuid.New(), uuid.New()
	f := &fake{row: Row{ID: uuid.New(), Username: "anna", EnabledProtocols: []byte(`["xray"]`)}, nodes: []fleet.LiveNode{{ID: n1, Name: "a"}, {ID: n2, Name: "b"}, {ID: n3, Name: "c"}}}
	f.lingering = map[uuid.UUID]fleet.Lingering{
		n1: {ObservedAt: "x", Users: []fleet.LingeringUser{{Email: f.row.ID.String(), Sessions: 2}, {Email: "anna", Sessions: 1}}},
		n2: {ObservedAt: "y", Users: []fleet.LingeringUser{{Email: "boris", Sessions: 4}}},
	}
	card, err := reader(f).Get(context.Background(), f.row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(card.LiveAfterRemoval) != 1 || card.LiveAfterRemoval[0].Sessions != 3 || card.LiveAfterRemoval[0].NodeName != "a" {
		t.Fatalf("got %+v", card.LiveAfterRemoval)
	}
}

func TestStoredProtocolsThatAreNotAListReadAsHysteria(t *testing.T) {
	for raw, want := range map[string]int{`["xray", 3, "naive"]`: 2, `{"x":1}`: 1, `null`: 1} {
		got := enabledProtocols([]byte(raw))
		if len(got) != want {
			t.Fatalf("%s: %v", raw, got)
		}
	}
}

func issues(t *testing.T, q string) string {
	t.Helper()
	v, err := url.ParseQuery(q)
	if err != nil {
		t.Fatal(err)
	}
	_, r := readFilter(v)
	if r == nil {
		return ""
	}
	blob, _ := json.Marshal(r.Fields["issues"])
	return string(blob)
}

// Every issue at once, in the schema's order, word for word as zod 4 gave them on
// 2026-11-10 (the old backend's ListUsersQuerySchema).
func TestTheRosterQueryRefusesAsZod(t *testing.T) {
	if got := issues(t, "page=abc&limit=501&search="); got != `[{"code":"invalid_type","expected":"number","message":"Invalid input: expected number, received NaN","path":["page"],"received":"NaN"},{"code":"too_big","inclusive":true,"maximum":500,"message":"Too big: expected number to be \u003c=500","origin":"number","path":["limit"]},{"code":"too_small","inclusive":true,"message":"Too small: expected string to have \u003e=1 characters","minimum":1,"origin":"string","path":["search"]}]` {
		t.Fatalf("got %s", got)
	}
	if got := issues(t, "routingPreset=zz"); got == "" || got[:30] != `[{"code":"invalid_union","erro` {
		t.Fatalf("got %s", got)
	}
	if got := issues(t, "page=1.5"); got != `[{"code":"invalid_type","expected":"int","format":"safeint","message":"Invalid input: expected int, received number","path":["page"]}]` {
		t.Fatalf("got %s", got)
	}
	if got := issues(t, "nodeId=none&routingPreset=any&sort=traffic&order=desc&page=2&limit=10&usedOver=0x10"); got != "" {
		t.Fatalf("refused %s", got)
	}
}
