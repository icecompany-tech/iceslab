package app

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestPersonalSourceWorkerRegistration(t *testing.T) {
	workers := river.NewWorkers()
	queues := make(map[string]river.QueueConfig)
	if registerPersonalSourceWorker(nil, workers, queues) == nil || queues[personalSourceQueue].MaxWorkers != 1 || personalSourceInterval != 20*time.Second {
		t.Fatal("expected one periodic personal source worker every 20 seconds")
	}
	args, opts := personalSourceJob()
	want := []rivertype.JobState{rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateRetryable, rivertype.JobStateScheduled}
	if args.Kind() != personalSourceQueue || opts.Queue != personalSourceQueue || opts.MaxAttempts != 1 || !slices.Equal(opts.UniqueOpts.ByState, want) {
		t.Fatal("scheduled sweeps must not overlap or create retry bursts")
	}
}

func TestPersonalSourceWorkerSelection(t *testing.T) {
	now := time.Now().UTC()
	user, node, product := uuid.New(), uuid.New(), uuid.New()
	private := productaccess.Assignment{ID: uuid.New(), ProductID: product, UserID: user, LeaseID: uuid.New(), LeaseVersion: 1}
	binding := productaccess.Binding{ProductID: product, BindingID: uuid.New(), NodeID: node, Active: true}
	ordinary := productaccess.Assignment{ID: uuid.New(), ProductID: product, UserID: uuid.New()}
	revoked, expired, denied := private, private, private
	revoked.UserID, revoked.Revoked = uuid.New(), true
	expired.UserID, expired.ExpiresAt = uuid.New(), now
	denied.UserID, denied.Denied = uuid.New(), true
	policy := &productaccess.Policy{Bindings: []productaccess.Binding{binding}, Assignments: []productaccess.Assignment{private, ordinary, revoked, expired, denied}}
	pair := personalPair{user, node}
	plans := personalTargets(policy, nil, now)
	if len(plans) != 1 || plans[pair].binding != binding.BindingID || plans[pair].assignment != private.ID || plans[pair].ambiguous {
		t.Fatal("selected a neighboring user, ordinary grant or tombstone")
	}
	old := productaccess.PersonalReceipt{UserID: revoked.UserID, NodeID: node, Revision: 41, ExpiresAt: now.UnixMilli()}
	pending := productaccess.PersonalReceipt{UserID: user, NodeID: uuid.New(), Revision: 42, Pending: true}
	plans = personalTargets(policy, []productaccess.PersonalReceipt{old, pending}, now)
	for _, r := range []productaccess.PersonalReceipt{old, pending} {
		target := plans[personalPair{r.UserID, r.NodeID}]
		if len(plans) != 3 || target.previous != r || target.binding != uuid.Nil {
			t.Fatal("missing cleanup obligation for a stale or pending receipt")
		}
	}
	other := binding
	other.BindingID = uuid.New()
	policy.Bindings = append(policy.Bindings, other)
	if !personalTargets(policy, nil, now)[pair].ambiguous {
		t.Fatal("selected a binding from an ambiguous product")
	}
	policy.Bindings = policy.Bindings[:1]
	second := private
	second.ID = uuid.New()
	policy.Assignments = append(policy.Assignments, second)
	if !personalTargets(policy, nil, now)[pair].ambiguous {
		t.Fatal("selected an assignment from duplicate grants")
	}
}

func personalWorkerFixture(now time.Time) personalGrant {
	r := productaccess.PersonalReceipt{
		AssignmentID: uuid.New(), BindingID: uuid.New(), UserID: uuid.New(), NodeID: uuid.New(),
		LeaseID: uuid.New(), XrayUUID: uuid.New(), AddressID: uuid.New(),
		AssignmentVersion: 1, BindingVersion: 2, LeaseVersion: 3, Revision: 11, ExpiresAt: now.Add(time.Minute).UnixMilli(),
	}
	return personalGrant{receipt: r, command: wire.PersonalSourceCommand{
		UserID: r.UserID.String(), BindingID: r.BindingID.String(), XrayUUID: r.XrayUUID.String(),
		LocalIP: "10.77.0.11", LeaseID: r.LeaseID.String(), LeaseVersion: r.LeaseVersion, Revision: r.Revision, ExpiresAt: r.ExpiresAt,
	}}
}

func TestPersonalSourceWorkerRechecksExactGrant(t *testing.T) {
	now := time.Now().UTC()
	sent := personalWorkerFixture(now)
	fresh := sent
	fresh.command.ExpiresAt += 1000
	fresh.receipt.ExpiresAt += 1000
	if !fresh.covers(sent, now) || sent.command.ExpiresAt != now.Add(time.Minute).UnixMilli() {
		t.Fatal("a later available deadline must preserve the original ACK")
	}
	if fresh.covers(sent, time.UnixMilli(sent.command.ExpiresAt)) {
		t.Fatal("accepted an expired ACK")
	}
	for name, mutate := range map[string]func(*personalGrant){
		"ip":         func(g *personalGrant) { g.command.LocalIP = "10.77.0.12" },
		"owner":      func(g *personalGrant) { g.receipt.UserID = uuid.New() },
		"assignment": func(g *personalGrant) { g.receipt.AssignmentVersion++ },
		"binding":    func(g *personalGrant) { g.receipt.BindingVersion++ },
		"lease":      func(g *personalGrant) { g.receipt.LeaseVersion++ },
		"credential": func(g *personalGrant) { g.command.XrayUUID = uuid.NewString() },
		"address":    func(g *personalGrant) { g.receipt.AddressID = uuid.New() },
		"pending":    func(g *personalGrant) { g.receipt.Pending = true },
		"revision":   func(g *personalGrant) { g.command.Revision++ },
		"deadline":   func(g *personalGrant) { g.command.ExpiresAt--; g.receipt.ExpiresAt-- },
	} {
		t.Run(name, func(t *testing.T) {
			changed := sent
			mutate(&changed)
			if changed.covers(sent, now) {
				t.Fatal("authorization changed while awaiting the ACK")
			}
		})
	}
}

func TestPersonalSourceWorkerPreservesConfirmedReceiptUntilRenewal(t *testing.T) {
	now := time.Now().UTC()
	previous := personalWorkerFixture(now).receipt
	next := previous
	next.Revision++
	next.ExpiresAt += 1000
	if !retainPersonalReceipt(previous, next, now) {
		t.Fatal("unchanged live receipt unnecessarily hidden")
	}
	if retainPersonalReceipt(previous, next, now.Add(20*time.Second)) {
		t.Fatal("missed renewal window")
	}
	previous.Pending = true
	if retainPersonalReceipt(previous, next, now) {
		t.Fatal("pending command treated as confirmed")
	}
	previous.Pending = false
	next.AssignmentVersion++
	if retainPersonalReceipt(previous, next, now) {
		t.Fatal("new assignment version reused an old receipt")
	}
}

type personalRemovalAgent struct {
	pair     personalPair
	revision int64
	err      error
}

func (a *personalRemovalAgent) ReconcilePersonalSource(context.Context, uuid.UUID, wire.PersonalSourceCommand) error {
	return errors.New("unexpected grant")
}

func (a *personalRemovalAgent) RemoveUser(_ context.Context, nodeID uuid.UUID, userID string, revision int64) error {
	a.pair, a.revision = personalPair{uuid.MustParse(userID), nodeID}, revision
	return a.err
}

func TestPersonalSourceWorkerWithdrawRequiresACK(t *testing.T) {
	pair := personalPair{uuid.New(), uuid.New()}
	agent := &personalRemovalAgent{err: errors.New("missing ACK")}
	dropped := false
	drop := func() error { dropped = true; return nil }
	if err := withdrawPersonalSource(t.Context(), agent, pair, 12, drop); err == nil || dropped || agent.pair != pair || agent.revision != 12 {
		t.Fatal("an unconfirmed removal erased the retry obligation")
	}
	agent.err = nil
	if err := withdrawPersonalSource(t.Context(), agent, pair, 13, drop); err != nil || !dropped || agent.revision != 13 {
		t.Fatal("confirmed removal did not retire its own receipt")
	}
}
