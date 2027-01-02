package cascades

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type fakeGREAgent struct {
	generation   uuid.UUID
	intent       *wire.GREAdmittedIntent
	offline      bool
	failActivate bool
}

type fakeGREAgents struct {
	agents map[uuid.UUID]*fakeGREAgent
	calls  []wire.GRECommand
}

func (pair *fakeGREAgents) ReadGREGeneration(_ context.Context, node uuid.UUID) (wire.GREGeneration, error) {
	a := pair.agents[node]
	if a == nil || a.offline {
		return wire.GREGeneration{}, errors.New("synthetic agent offline")
	}
	return wire.GREGeneration{NodeID: node, Generation: a.generation}, nil
}

func (pair *fakeGREAgents) AdmitGREIntent(_ context.Context, node uuid.UUID, i wire.GREAdmittedIntent, deadline time.Time) error {
	a := pair.agents[node]
	if a == nil || a.offline || a.generation != i.Generation || i.NodeID != node || !time.Now().Before(deadline) || !time.Now().Before(i.ValidUntil) {
		return errors.New("invalid synthetic intent")
	}
	if a.intent != nil && a.intent.GREIdentity == i.GREIdentity && *a.intent != i {
		prior := *a.intent
		prior.ValidUntil = i.ValidUntil
		if !i.RemoveOnly || !a.intent.RemoveOnly || prior != i ||
			time.Now().Before(a.intent.ValidUntil) || !a.intent.ValidUntil.Before(i.ValidUntil) {
			return errors.New("intent lease or material changed")
		}
	}
	a.intent = &i
	return nil
}

func (pair *fakeGREAgents) SendGRECommand(_ context.Context, node uuid.UUID, c wire.GRECommand, deadline time.Time) (wire.GREACK, error) {
	a := pair.agents[node]
	if a == nil || a.offline || a.intent == nil || a.intent.GREIdentity != c.GREIdentity || !time.Now().Before(deadline) {
		return wire.GREACK{}, errors.New("command did not match admitted local intent")
	}
	if a.intent.RemoveOnly != (c.Command == wire.GRERemove) {
		return wire.GREACK{}, errors.New("wrong phase for synthetic intent")
	}
	pair.calls = append(pair.calls, c)
	ack := wire.GREACK{GREIdentity: c.GREIdentity}
	switch c.Command {
	case wire.GREPrepare:
		ack.Phase = wire.GREPrepared
		a.intent.ValidUntil = a.intent.ValidUntil.UTC()
		expires := a.intent.ValidUntil.Add(-time.Second)
		ack.ExpiresAt = &expires
	case wire.GREProbe:
		ack.Phase = wire.GREProbed
		expires := a.intent.ValidUntil.Add(-2 * time.Second)
		ack.ExpiresAt = &expires
	case wire.GREActivate:
		if a.failActivate {
			return wire.GREACK{}, errors.New("synthetic process refused activation")
		}
		ack.Phase = wire.GREActivated
		expires := a.intent.ValidUntil.Add(-3 * time.Second)
		ack.ExpiresAt = &expires
	case wire.GRERemove:
		ack.Phase = wire.GRERemoved
	case wire.GREPrepared, wire.GREProbed, wire.GREActivated, wire.GRERemoved:
		return wire.GREACK{}, errors.New("synthetic agent expected a command, got an ACK phase")
	default:
		return wire.GREACK{}, errors.New("unknown synthetic phase")
	}
	return ack, nil
}

func checkGREWorkerPostgres(t *testing.T, w *Writer, allocation GREAllocation) {
	t.Helper()
	ctx := t.Context()
	a, b := &fakeGREAgent{generation: uuid.New()}, &fakeGREAgent{generation: uuid.New(), failActivate: true}
	pair := &fakeGREAgents{agents: map[uuid.UUID]*fakeGREAgent{allocation.From: a, allocation.To: b}}
	now := time.Now().UTC()
	started, err := w.StartGREAttempt(ctx, allocation.LinkID, uuid.New(), allocation.Revision, GREGenerations{From: a.generation, To: b.generation}, now)
	if err != nil || len(started.Commands) != 2 {
		t.Fatalf("start synthetic worker attempt: %v", err)
	}
	first := started.Commands[0]
	if err := pair.AdmitGREIntent(ctx, first.NodeID, first.Intent, first.Deadline); err != nil {
		t.Fatal(err)
	}
	if _, err := w.DispatchGRE(ctx, pair, first); err != nil {
		t.Fatal(err)
	}
	restarted := NewWriter(w.db, WriterDependencies{})
	links, err := restarted.PendingGRELinks(ctx)
	if err != nil || len(links) == 0 {
		t.Fatalf("restart lost pending work: %v", err)
	}
	partial, err := restarted.RunGRELink(ctx, pair, allocation.LinkID)
	if err == nil || partial.Ready || partial.Phase != wire.GRERemove || len(partial.Commands) != 2 {
		t.Fatalf("partial activation did not schedule pair cleanup: %+v %v", partial, err)
	}
	if len(pair.calls) != 6 || pair.calls[1].NodeID != allocation.To ||
		pair.calls[2].Command != wire.GREProbe || pair.calls[4].Command != wire.GREActivate {
		t.Fatalf("worker did not resume remaining phases: %d commands", len(pair.calls))
	}
	if !partial.Commands[0].Intent.RemoveOnly || !partial.Commands[0].Intent.ValidUntil.Equal(partial.Commands[0].Deadline) ||
		partial.Commands[0].Revision == first.Revision || !a.intent.ValidUntil.Equal(first.Intent.ValidUntil) {
		t.Fatal("cleanup changed apply lease, lacked remove-only or used the old revision")
	}

	b.offline = true
	progress, err := restarted.RunGRELink(ctx, pair, allocation.LinkID)
	if err == nil || progress.Ready || progress.Phase != wire.GRERemove || len(progress.Commands) != 1 ||
		progress.Commands[0].NodeID != allocation.To {
		t.Fatalf("reachable peer did not close independently: %+v %v", progress, err)
	}
	b.offline = false
	progress, err = restarted.RunGRELink(ctx, pair, allocation.LinkID)
	if err != nil || progress.Ready || progress.Phase != wire.GRERemoved || len(progress.Commands) != 0 {
		t.Fatalf("did not resume remaining removal: %+v %v", progress, err)
	}
	count := len(pair.calls)
	if again, err := restarted.RunGRELink(ctx, pair, allocation.LinkID); err != nil || again.Phase != wire.GRERemoved || len(pair.calls) != count {
		t.Fatalf("removal was not idempotent: %+v %v", again, err)
	}
}
