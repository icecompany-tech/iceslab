package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

const (
	personalSourceQueue             = "personal_source_reconcile"
	personalSourceInterval          = 20 * time.Second
	personalSourcePairTimeout       = 12 * time.Second
	personalSourceWithdrawalTimeout = 5 * time.Second
)

// PersonalSourceAgent must verify the full ACK, including the revision and deadline.
type PersonalSourceAgent interface {
	ReconcilePersonalSource(context.Context, uuid.UUID, wire.PersonalSourceCommand) error
	RemoveUser(context.Context, uuid.UUID, string, int64) error
}

type personalSourceArgs struct{}

func (personalSourceArgs) Kind() string { return personalSourceQueue }

type personalSourceWorker struct {
	river.WorkerDefaults[personalSourceArgs]
	pool *pgxpool.Pool
}

func (w *personalSourceWorker) Work(ctx context.Context, _ *river.Job[personalSourceArgs]) error {
	return reconcilePersonalSources(ctx, w.pool, func(conn *pgxpool.Conn) (PersonalSourceAgent, func()) {
		// Use the session holding the delivery locks. Taking another pool
		// connection for identity lookup could exhaust a small pool.
		transport := fleet.NewUserTransport(fleet.NewNodes(conn))
		return transport, transport.CloseIdleConnections
	})
}

func personalSourceJob() (river.JobArgs, *river.InsertOpts) {
	return personalSourceArgs{}, &river.InsertOpts{
		Queue: personalSourceQueue, MaxAttempts: 1,
		UniqueOpts: river.UniqueOpts{ByState: []rivertype.JobState{
			rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning,
			rivertype.JobStateRetryable, rivertype.JobStateScheduled,
		}},
	}
}

func registerPersonalSourceWorker(pool *pgxpool.Pool, workers *river.Workers, queues map[string]river.QueueConfig) *river.PeriodicJob {
	river.AddWorker(workers, &personalSourceWorker{pool: pool})
	queues[personalSourceQueue] = river.QueueConfig{MaxWorkers: 1}
	return river.NewPeriodicJob(river.PeriodicInterval(personalSourceInterval), personalSourceJob,
		&river.PeriodicJobOpts{ID: personalSourceQueue, RunOnStart: true})
}

type personalPair struct{ user, node uuid.UUID }

type personalTarget struct {
	binding, assignment uuid.UUID
	ambiguous           bool
	previous            productaccess.PersonalReceipt
}

func personalTargets(policy *productaccess.Policy, receipts []productaccess.PersonalReceipt, now time.Time) map[personalPair]personalTarget {
	targets := make(map[personalPair]personalTarget)
	// Old evidence also identifies subjects that disappeared from the live
	// policy. Never derive a recurring withdrawal from a revoked row alone.
	for _, r := range receipts {
		if r.UserID != uuid.Nil && r.NodeID != uuid.Nil {
			targets[personalPair{r.UserID, r.NodeID}] = personalTarget{previous: r}
		}
	}
	bindings := make(map[uuid.UUID][]productaccess.Binding)
	for _, b := range policy.Bindings {
		if b.Active {
			bindings[b.ProductID] = append(bindings[b.ProductID], b)
		}
	}
	for _, a := range policy.Assignments {
		if a.LeaseID == uuid.Nil || a.LeaseVersion <= 0 || a.UserID == uuid.Nil || a.SquadID != uuid.Nil ||
			a.Denied || a.Revoked || (!a.ExpiresAt.IsZero() && !now.Before(a.ExpiresAt)) {
			continue
		}
		for _, b := range bindings[a.ProductID] {
			pair := personalPair{a.UserID, b.NodeID}
			target := targets[pair]
			if target.assignment != uuid.Nil {
				target.ambiguous = true
			}
			target.binding, target.assignment = b.BindingID, a.ID
			targets[pair] = target
		}
	}
	return targets
}

func readPersonalTargets(ctx context.Context, tx pgx.Tx) (map[personalPair]personalTarget, error) {
	policy, err := productaccess.Load(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("load personal policy: %w", err)
	}
	receipts, err := productaccess.ListPersonalReceipts(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("load personal receipts: %w", err)
	}
	return personalTargets(policy, receipts, time.Now().UTC()), nil
}

// ReconcilePersonalSources reconciles only personal assignments and durable
// receipt owners. A missing ACK cannot authorize ordinary delivery.
func ReconcilePersonalSources(ctx context.Context, pool *pgxpool.Pool, agent PersonalSourceAgent) error {
	if agent == nil {
		return errors.New("missing personal source agent")
	}
	return reconcilePersonalSources(ctx, pool, func(*pgxpool.Conn) (PersonalSourceAgent, func()) {
		return agent, func() {}
	})
}

func reconcilePersonalSources(ctx context.Context, pool *pgxpool.Pool, open func(*pgxpool.Conn) (PersonalSourceAgent, func())) error {
	if pool == nil {
		return errors.New("missing personal source store")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	// Discovery is only a work list. Re-read the policy under delivery locks.
	byNode := make(map[uuid.UUID][]personalPair)
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		targets, err := readPersonalTargets(ctx, tx)
		if err != nil {
			return err
		}
		for pair := range targets {
			byNode[pair.node] = append(byNode[pair.node], pair)
		}
		return nil
	})
	if err != nil {
		return errors.New("personal source discovery failed")
	}
	// The entry lock is per node. Process its users serially while other
	// nodes can still progress through the bounded scheduler pool.
	nodes := make([]uuid.UUID, 0, len(byNode))
	for node := range byNode {
		nodes = append(nodes, node)
	}
	return runScheduledItems(ctx, nodes, func(ctx context.Context, node uuid.UUID) error {
		var failed bool
		for _, pair := range byNode[node] {
			if ctx.Err() != nil {
				return fmt.Errorf("personal source sweep interrupted: %w", ctx.Err())
			}
			call, stop := context.WithTimeout(ctx, personalSourcePairTimeout)
			err := membership.WithPersonalDelivery(call, pool, pair.user, pair.node, func(conn *pgxpool.Conn) error {
				agent, closeAgent := open(conn)
				defer closeAgent()
				return reconcilePersonalPair(call, conn, pair, agent)
			})
			stop()
			failed = failed || err != nil
		}
		if failed {
			return errors.New("personal source delivery failed")
		}
		return nil
	})
}

type personalGrant struct {
	command wire.PersonalSourceCommand
	receipt productaccess.PersonalReceipt
}

// A fresh inventory may permit a longer lifetime. Only the agent's original
// deadline is proven. A shorter window cannot cover the command already sent.
func (g personalGrant) covers(sent personalGrant, now time.Time) bool {
	if sent.command.Validate(now) != nil || g.command.ExpiresAt < sent.command.ExpiresAt ||
		g.receipt.ExpiresAt < sent.receipt.ExpiresAt || sent.receipt.ExpiresAt != sent.command.ExpiresAt {
		return false
	}
	g.command.ExpiresAt, g.receipt.ExpiresAt = sent.command.ExpiresAt, sent.receipt.ExpiresAt
	return g == sent
}

func retainPersonalReceipt(previous, current productaccess.PersonalReceipt, now time.Time) bool {
	if previous.Pending || previous.Revision <= 0 || previous.ExpiresAt > current.ExpiresAt ||
		previous.ExpiresAt <= now.Add(2*personalSourceInterval).UnixMilli() {
		return false
	}
	current.Revision, current.ExpiresAt = previous.Revision, previous.ExpiresAt
	return previous == current
}

// A pending record is a durable withdrawal obligation, never proof for a
// subscription. It must commit before the first byte can reach the agent.
func preparePersonalDelivery(ctx context.Context, conn *pgxpool.Conn, pair personalPair, revision int64) (personalGrant, bool, error) {
	var send personalGrant
	var hadReceipt bool
	err := pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		targets, err := readPersonalTargets(ctx, tx)
		if err != nil {
			return err
		}
		target, exists := targets[pair]
		if !exists {
			return nil // Another delivery already withdrew this pair.
		}
		hadReceipt = target.previous.Revision > 0
		if target.ambiguous || target.binding == uuid.Nil {
			return subscribers.ErrPersonalSourceDenied
		}
		cmd, receipt, err := resolvePersonalCommand(ctx, tx, pair.user, target.binding, pair.node, revision, time.Now().UTC())
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		if receipt.AssignmentID != target.assignment || receipt.Pending || cmd.Validate(now) != nil {
			return subscribers.ErrPersonalSourceDenied
		}
		if retainPersonalReceipt(target.previous, receipt, now) {
			return nil
		}
		send = personalGrant{cmd, receipt}
		receipt.Pending = true
		if err := productaccess.PutPersonalReceipt(ctx, tx, receipt); err != nil {
			return fmt.Errorf("record pending personal delivery: %w", err)
		}
		return nil
	})
	if err != nil {
		return personalGrant{}, hadReceipt, fmt.Errorf("prepare personal delivery: %w", err)
	}
	return send, hadReceipt, nil
}

func confirmPersonalDelivery(ctx context.Context, conn *pgxpool.Conn, sent personalGrant) error {
	r := sent.receipt
	err := pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		cmd, current, err := resolvePersonalCommand(ctx, tx, r.UserID, r.BindingID, r.NodeID, r.Revision, time.Now().UTC())
		if err != nil {
			return err
		}
		fresh := personalGrant{cmd, current}
		if !fresh.covers(sent, time.Now().UTC()) {
			return subscribers.ErrPersonalSourceDenied
		}
		// Put promotes only the matching pending revision, with its original
		// expiry. Never publish the freshly calculated, possibly later expiry.
		if err := productaccess.PutPersonalReceipt(ctx, tx, r); err != nil {
			return fmt.Errorf("confirm personal delivery: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("recheck personal delivery: %w", err)
	}
	return nil
}

func reconcilePersonalPair(ctx context.Context, conn *pgxpool.Conn, pair personalPair, agent PersonalSourceAgent) error {
	revision, err := membership.NextPersonalRevision(ctx, conn)
	if err != nil {
		return fmt.Errorf("reserve personal delivery revision: %w", err)
	}
	grant, hadReceipt, err := preparePersonalDelivery(ctx, conn, pair, revision)
	// Discovery alone is not proof the agent ever held a personal grant.
	// Do not remove ordinary access for an unrelated or ineligible pair.
	if err != nil && !hadReceipt {
		if errors.Is(err, subscribers.ErrPersonalSourceDenied) {
			return nil
		}
		return err
	}
	if err == nil && grant.command.Revision == 0 {
		return nil
	}
	if err == nil {
		err = agent.ReconcilePersonalSource(ctx, pair.node, grant.command)
		// A definitive 404/405/501 from the pinned peer on the very first
		// request cannot have installed a grant. A timeout or prior pending
		// command still requires a fenced withdrawal.
		if !hadReceipt && errors.Is(err, fleet.ErrAgentPersonalSourceUnsupported) {
			fence, fenceErr := membership.NextPersonalRevision(ctx, conn)
			if fenceErr != nil || fence <= revision {
				return errors.New("could not fence unsupported delivery")
			}
			if dropErr := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
				return productaccess.DropPersonalReceipt(ctx, tx, pair.user, pair.node, fence)
			}); dropErr != nil {
				return fmt.Errorf("discard unsupported delivery: %w", dropErr)
			}
			return fleet.ErrAgentPersonalSourceUnsupported
		}
		if err == nil {
			err = confirmPersonalDelivery(ctx, conn, grant)
		}
		if err == nil && grant.command.Validate(time.Now().UTC()) == nil {
			return nil
		}
	}
	// A canceled request or missing ACK can still have applied remotely.
	// Keep the session locks through a separate, bounded withdrawal attempt.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), personalSourceWithdrawalTimeout)
	defer cancel()
	next, revErr := membership.NextPersonalRevision(cleanup, conn)
	if revErr != nil || next <= revision {
		return errors.New("could not fence personal withdrawal")
	}
	if err := withdrawPersonalSource(cleanup, agent, pair, next, func() error {
		if err := pgx.BeginFunc(cleanup, conn, func(tx pgx.Tx) error {
			return productaccess.DropPersonalReceipt(cleanup, tx, pair.user, pair.node, next)
		}); err != nil {
			return fmt.Errorf("persist personal withdrawal: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}
	if !errors.Is(err, subscribers.ErrPersonalSourceDenied) {
		return errors.New("personal delivery failed and was withdrawn")
	}
	return nil
}

func withdrawPersonalSource(ctx context.Context, agent PersonalSourceAgent, pair personalPair, revision int64, drop func() error) error {
	if err := agent.RemoveUser(ctx, pair.node, pair.user.String(), revision); err != nil {
		// Retain pending and obsolete receipts for the next sweep.
		return errors.New("personal withdrawal was not acknowledged")
	}
	return drop()
}
