package cascades

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	provisioning "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
)

var savedAt = time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)

// A chain the node reports down breaks the hop in the agent's words; no words is
// said so.
func TestADownChainBreaksTheHop(t *testing.T) {
	got := brokenReason([]byte(`{"running":false,"error":""}`), provisioning.NodeSync{}, savedAt)
	if got == nil || *got != "chain process not running: no reason given" {
		t.Fatalf("got %v", got)
	}
	if brokenReason([]byte(`{"running":true}`), provisioning.NodeSync{}, savedAt) != nil {
		t.Fatal("a running chain broke the hop")
	}
}

// A push refused at or after the save and not followed by a success breaks it; one
// refused before the save, or followed by a success, does not.
func TestARefusedPushAfterTheSaveBreaksTheHop(t *testing.T) {
	refused := []byte(`{"at":"2026-11-10T12:00:00.000Z","message":"core rejected the config"}`)
	if got := brokenReason(nil, provisioning.NodeSync{LastError: refused}, savedAt); got == nil || *got != "core rejected the config" {
		t.Fatalf("at the save: %v", got)
	}
	later := savedAt.Add(time.Second)
	if brokenReason(nil, provisioning.NodeSync{LastError: refused, LastInboundSyncAt: &later}, savedAt) != nil {
		t.Fatal("a success after the refusal still broke the hop")
	}
	if brokenReason(nil, provisioning.NodeSync{LastError: refused}, savedAt.Add(time.Millisecond)) != nil {
		t.Fatal("a refusal before the save broke the hop")
	}
}

type statusFixture struct {
	members topology.Saved
	states  map[uuid.UUID]fleet.NodeState
	pushes  map[uuid.UUID]provisioning.NodeSync
}

func (f statusFixture) SavedCascade(context.Context, uuid.UUID) (topology.Saved, bool, error) {
	return f.members, true, nil
}
func (f statusFixture) States(context.Context, []uuid.UUID) (map[uuid.UUID]fleet.NodeState, error) {
	return f.states, nil
}
func (f statusFixture) Of(context.Context, []uuid.UUID) (map[uuid.UUID]provisioning.NodeSync, error) {
	return f.pushes, nil
}

func TestStatusUsesAcknowledgementsFromThisSave(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	withinMillisecond := savedAt.Add(999 * time.Microsecond)
	later := savedAt.Add(time.Millisecond)
	refusal := []byte(`{"at":"2026-11-10T12:00:00.000Z","message":"fixture rejection"}`)
	f := statusFixture{
		members: topology.Saved{At: savedAt, Nodes: []uuid.UUID{a, b}},
		states:  map[uuid.UUID]fleet.NodeState{a: {Name: "entry", Status: "offline"}, b: {Name: "exit", Status: "online"}},
		pushes:  map[uuid.UUID]provisioning.NodeSync{a: {LastInboundSyncAt: &later}, b: {LastInboundSyncAt: &withinMillisecond}},
	}
	view := New(f, f, f)
	read := func() Status {
		t.Helper()
		got, err := view.Status(t.Context(), uuid.Nil)
		if err != nil || len(got.Hops) != 2 {
			t.Fatalf("status hops = %d, err = %v", len(got.Hops), err)
		}
		return got
	}
	first := read()
	if first.Done || first.Broken != nil || first.Hops[0].NodeID != a || first.Hops[0].Online || !first.Hops[0].Applied || first.Hops[1].Applied {
		t.Fatalf("unexpected pending status: %+v", first)
	}
	f.pushes[b] = provisioning.NodeSync{LastError: refusal}
	if s := read(); s.Done || s.Broken == nil || *s.Broken != "exit: fixture rejection" {
		t.Fatalf("unacknowledged refusal: %+v", s)
	}
	f.pushes[b] = provisioning.NodeSync{LastError: refusal, LastInboundSyncAt: &later}
	if s := read(); !s.Done || s.Broken != nil || s.Hops[0].Online {
		t.Fatalf("acknowledgements survive going offline: %+v", s)
	}

	f.members.Nodes = nil
	empty, err := New(f, nil, nil).Status(t.Context(), uuid.Nil)
	if err != nil || empty.Done || empty.Broken != nil || empty.Hops == nil || len(empty.Hops) != 0 {
		t.Fatalf("empty cascade: %+v, err = %v", empty, err)
	}
}
