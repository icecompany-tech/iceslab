package membership

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract/sqlcgen"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	provision "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"
)

type Queue struct{ client *river.Client[pgx.Tx] }

func NewQueue(pool *pgxpool.Pool, logger *slog.Logger) (*Queue, error) {
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{Schema: schemaName, Logger: logger})
	if err != nil {
		return nil, fmt.Errorf("initialize membership queue: %w", err)
	}
	return &Queue{client: client}, nil
}

// Enqueue every committed change. Deduplicating against a running job can lose
// an edit that commits between the worker's read and River's completion.
func (q *Queue) EnqueueMembership(ctx context.Context, tx pgx.Tx, userID uuid.UUID) error {
	return q.enqueue(ctx, tx, Changed{UserID: userID})
}

// EnqueueCredentialChange also expedites withdrawal of the old credentials
// for an active user. A subscription URL change alone does not qualify.
func (q *Queue) EnqueueCredentialChange(ctx context.Context, tx pgx.Tx, userID uuid.UUID) error {
	return q.enqueue(ctx, tx, Changed{UserID: userID, CredentialsChanged: true})
}

func (q *Queue) enqueue(ctx context.Context, tx pgx.Tx, change Changed) error {
	if err := invalidateDeniedAWGGrants(ctx, tx, change.UserID); err != nil {
		return err
	}
	_, err := q.client.InsertTx(ctx, tx, change, &river.InsertOpts{Queue: queueName})
	if err != nil {
		return fmt.Errorf("enqueue membership change: %w", err)
	}
	return nil
}

func Migrate(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger) error {
	if err := schema.UpMemberships(ctx, pool, logger); err != nil {
		return fmt.Errorf("prepare membership queue: %w", err)
	}
	return nil
}

type fanoutWorker struct {
	river.WorkerDefaults[Changed]
	pool *pgxpool.Pool
}

func (w *fanoutWorker) Work(ctx context.Context, job *river.Job[Changed]) error {
	client := river.ClientFromContext[pgx.Tx](ctx)
	err := pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		nodes, err := fleet.NewNodes(tx).MembershipNodeIDs(ctx)
		if err != nil {
			return fmt.Errorf("read managed nodes: %w", err)
		}
		opts := liveNodeJobOptions()
		jobs := make([]river.InsertManyParams, 0, len(nodes))
		for _, id := range nodes {
			jobs = append(jobs, river.InsertManyParams{Args: NodeChange{UserID: job.Args.UserID, NodeID: id}, InsertOpts: &opts})
		}
		if len(jobs) > 0 {
			inserted, err := client.InsertManyTx(ctx, tx, jobs)
			if err != nil {
				return fmt.Errorf("insert node jobs: %w", err)
			}
			if err := reconcileDeferredNodes(ctx, tx, client, job.Args, inserted); err != nil {
				return err
			}
		}
		// A retry after a crash must not fan out an already committed parent again.
		_, err = river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job)
		if err != nil {
			return fmt.Errorf("complete membership fanout: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("commit node jobs: %w", err)
	}
	return nil
}

// Keep the existing offline/awaiting schedule. Retrying sooner on every edit
// would cause a burst of requests to an unavailable node. Healthy workers pick
// up a due job on River's regular scheduler interval.
func liveNodeJobOptions() river.InsertOpts {
	return river.InsertOpts{
		Queue: queueName,
		UniqueOpts: river.UniqueOpts{
			ByArgs: true,
			ByState: []rivertype.JobState{
				rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable,
				rivertype.JobStateRunning, rivertype.JobStateScheduled,
			},
		},
	}
}

func unsupportedRetry(result *rivertype.JobInsertResult) bool {
	return result.UniqueSkippedAsDuplicate && pendingUnsupported(result.Job)
}

func pendingUnsupported(row *rivertype.JobRow) bool {
	if row.State != rivertype.JobStateScheduled || row.Attempt >= row.MaxAttempts {
		return false
	}
	var meta struct {
		Output deliveryResult `json:"output"`
	}
	return json.Unmarshal(row.Metadata, &meta) == nil && meta.Output.State == "agent-unsupported" &&
		meta.Output.Revision > 0 && meta.Output.Action == ""
}

func blockedOnLastAttempt(result *rivertype.JobInsertResult) bool {
	return result.UniqueSkippedAsDuplicate && result.Job.Attempt >= result.Job.MaxAttempts
}

const deferredNodeDelay = 5 * time.Second

// Exhausted jobs need a successor. For an in-flight withdrawal, observe
// just the conflicting attempt and never create a successor on completion.
type nodeChangeAfter struct {
	NodeChange
	BlockedBy    int64 `json:"blockedByJobId"`
	WatchAttempt int64 `json:"watchAttempt,omitempty"`
}

func (nodeChangeAfter) Kind() string { return "membership_node_after" }

func reconcileDeferredNodes(ctx context.Context, tx pgx.Tx, client *river.Client[pgx.Tx], change Changed, inserted []*rivertype.JobInsertResult) error {
	opts := liveNodeJobOptions()
	opts.ScheduledAt = time.Now().Add(deferredNodeDelay)
	var deferred []river.InsertManyParams
	expedite, checked := change.CredentialsChanged, change.CredentialsChanged
	for _, result := range inserted {
		if !result.UniqueSkippedAsDuplicate {
			continue
		}
		row := result.Job
		var watch int64
		if !blockedOnLastAttempt(result) {
			if row.State != rivertype.JobStateRunning && !unsupportedRetry(result) {
				continue
			}
			if !checked {
				withdraw, err := subscribers.NeedsAccountWithdrawal(ctx, tx, change.UserID, time.Now())
				if err != nil {
					return fmt.Errorf("check account withdrawal: %w", err)
				}
				expedite, checked = withdraw, true
			}
			if !expedite {
				continue
			}
			if row.State == rivertype.JobStateScheduled {
				// InsertManyTx locks the conflicting row until commit.
				if _, err := client.JobRetryTx(ctx, tx, row.ID); err != nil {
					return fmt.Errorf("advance pending membership withdrawal: %w", err)
				}
				continue
			}
			// Work releases membership locks before River persists a snooze.
			// Wait outside the fanout transaction for that specific outcome.
			if row.AttemptedAt == nil || row.AttemptedAt.UnixMicro() <= 0 {
				return errors.New("running node delivery has no attempt timestamp")
			}
			watch = row.AttemptedAt.UnixMicro()
		}
		var pair NodeChange
		if err := json.Unmarshal(result.Job.EncodedArgs, &pair); err != nil {
			return fmt.Errorf("read blocked node delivery: %w", err)
		}
		deferred = append(deferred, river.InsertManyParams{
			Args:       nodeChangeAfter{NodeChange: pair, BlockedBy: row.ID, WatchAttempt: watch},
			InsertOpts: &opts,
		})
	}
	if len(deferred) > 0 {
		if _, err := client.InsertManyTx(ctx, tx, deferred); err != nil {
			return fmt.Errorf("insert deferred node jobs: %w", err)
		}
	}
	return nil
}

type nodeAfterWorker struct {
	river.WorkerDefaults[nodeChangeAfter]
	pool *pgxpool.Pool
}

func (w *nodeAfterWorker) Work(ctx context.Context, job *river.Job[nodeChangeAfter]) error {
	client := river.ClientFromContext[pgx.Tx](ctx)
	opts := pgx.TxOptions{}
	if job.Args.WatchAttempt != 0 {
		// JobRetryTx may retry a completed row. A concurrent state change
		// after JobGetTx must abort this transaction instead.
		opts.IsoLevel = pgx.RepeatableRead
	}
	if err := pgx.BeginTxFunc(ctx, w.pool, opts, func(tx pgx.Tx) error {
		if job.Args.WatchAttempt != 0 {
			if err := retryObservedWithdrawal(ctx, tx, client, job.Args); err != nil {
				return err
			}
		} else {
			opts := liveNodeJobOptions()
			result, err := client.InsertTx(ctx, tx, job.Args.NodeChange, &opts)
			if err != nil {
				return fmt.Errorf("retry deferred node enqueue: %w", err)
			}
			if blockedOnLastAttempt(result) {
				return fmt.Errorf("waiting for exhausted node delivery: %w", river.JobSnooze(deferredNodeDelay))
			}
		}
		if _, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job); err != nil {
			return fmt.Errorf("complete deferred node enqueue: %w", err)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("commit deferred node enqueue: %w", err)
	}
	return nil
}

func retryObservedWithdrawal(ctx context.Context, tx pgx.Tx, client *river.Client[pgx.Tx], watch nodeChangeAfter) error {
	row, err := client.JobGetTx(ctx, tx, watch.BlockedBy)
	if errors.Is(err, rivertype.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read observed node delivery: %w", err)
	}
	if !watch.matches(row) {
		return nil
	}
	if row.State == rivertype.JobStateRunning {
		return fmt.Errorf("waiting for node delivery outcome: %w", river.JobSnooze(deferredNodeDelay))
	}
	if pendingUnsupported(row) {
		if _, err := client.JobRetryTx(ctx, tx, row.ID); err != nil {
			return fmt.Errorf("advance observed withdrawal: %w", err)
		}
	}
	return nil
}

func (watch nodeChangeAfter) matches(row *rivertype.JobRow) bool {
	if row.ID != watch.BlockedBy || row.Kind != (NodeChange{}).Kind() || row.Queue != queueName ||
		row.AttemptedAt == nil || watch.WatchAttempt <= 0 || row.AttemptedAt.UnixMicro() != watch.WatchAttempt {
		return false
	}
	var pair NodeChange
	return json.Unmarshal(row.EncodedArgs, &pair) == nil && pair == watch.NodeChange
}

func Run(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.Default()
	}
	return runMemberships(ctx, pool, logger, &nodeWorker{pool: pool, logger: logger})
}

func runMemberships(ctx context.Context, pool *pgxpool.Pool, logger *slog.Logger, delivery river.Worker[NodeChange]) error {
	workers := river.NewWorkers()
	river.AddWorker(workers, &fanoutWorker{pool: pool})
	river.AddWorker(workers, delivery)
	river.AddWorker(workers, &nodeAfterWorker{pool: pool})
	river.AddWorker(workers, &entryRosterSweeper{pool: pool})
	river.AddWorker(workers, &entryRosterProbeWorker{pool: pool})
	river.AddWorker(workers, &entryRestoreWorker{pool: pool})
	river.AddWorker(workers, &inboundSyncWorker{pool: pool})
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		Schema: schemaName, Logger: logger, Workers: workers,
		Queues:       map[string]river.QueueConfig{queueName: {MaxWorkers: 4}, entryRosterQueue: {MaxWorkers: 2}, inboundSyncQueue: {MaxWorkers: 2}},
		PeriodicJobs: []*river.PeriodicJob{entryRosterPeriodic()},
	})
	if err != nil {
		return fmt.Errorf("initialize membership workers: %w", err)
	}
	if err = client.Start(fleet.WithProfileLifetime(ctx)); err != nil {
		return fmt.Errorf("start membership workers: %w", err)
	}
	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := client.StopAndCancel(shutdown); err != nil {
		return fmt.Errorf("stop membership workers: %w", err)
	}
	return nil
}

type nodeWorker struct {
	river.WorkerDefaults[NodeChange]
	pool   *pgxpool.Pool
	logger *slog.Logger
}

// releaseLocks uses a fresh context even if the job timed out. Quarantine the
// connection if the server did not confirm that its session locks were released.
func releaseLocks(conn *pgxpool.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := sqlcgen.New(conn).ReleaseDeliveryLocks(ctx); err != nil {
		_ = conn.Hijack().Close(ctx)
		return
	}
	conn.Release()
}

func (w *nodeWorker) Work(ctx context.Context, job *river.Job[NodeChange]) error {
	err := w.deliver(ctx, job)
	if err != nil && ctx.Err() != nil {
		// A worker shutdown can interrupt a database read or reservation just
		// as it can interrupt HTTP. Preserve the job even on its last attempt.
		return fmt.Errorf("membership delivery interrupted: %w", river.JobSnooze(0))
	}
	return err
}

func (w *nodeWorker) deliver(ctx context.Context, job *river.Job[NodeChange]) error {
	user, node := job.Args.UserID, job.Args.NodeID
	conn, err := w.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire membership connection: %w", err)
	}
	defer releaseLocks(conn)
	if err := lockInboundDelivery(ctx, conn, node, false); err != nil {
		return err
	}
	if err := lockMemberDelivery(ctx, conn, user, node); err != nil {
		return err
	}

	target, err := w.prepareNodeMembership(ctx, conn, user, node)
	if err != nil {
		return err
	}
	transport := fleet.NewUserTransport(fleet.NewNodes(conn))
	defer transport.CloseIdleConnections()
	if target != nil {
		result, owned, err := reconcilePersonalMembershipLocked(ctx, conn, user, node, transport)
		if err != nil {
			if owned {
				return waitDelivery(ctx, "personal-unconfirmed", result.Revision, 15*time.Second)
			}
			return err
		}
		if owned {
			// An ordinary grant must wait for the source worker to finish
			// the withdrawal. Never replace a personal route with Direct.
			if result.State != "personal-retained" && target.Action != subscribers.MembershipRemove {
				return waitDelivery(ctx, "personal-withdrawing", result.Revision, 15*time.Second)
			}
			return completeNode(ctx, conn, job, result)
		}
	}
	if target != nil && target.CascadeAdd != nil {
		return reconcileEntry(ctx, conn, job, transport)
	}
	return deliverTarget(ctx, conn, job, transport, target)
}

// ReconcilePersonalMembership runs the personal part of an ordinary node
// change. It cannot send a Direct grant. The returned bool reports whether
// the pair is owned by personal delivery, including a pending withdrawal.
func ReconcilePersonalMembership(ctx context.Context, pool *pgxpool.Pool, user, node uuid.UUID, agent PersonalWithdrawal) (bool, error) {
	if agent == nil {
		return false, errors.New("missing personal membership agent")
	}
	var owned bool
	err := WithPersonalDelivery(ctx, pool, user, node, func(conn *pgxpool.Conn) error {
		var err error
		_, owned, err = reconcilePersonalMembershipLocked(ctx, conn, user, node, agent)
		return err
	})
	return owned, err
}

func reconcilePersonalMembershipLocked(ctx context.Context, conn *pgxpool.Conn, user, node uuid.UUID, agent PersonalWithdrawal) (deliveryResult, bool, error) {
	r, owned, err := personalReceiptFor(ctx, conn, user, node)
	if err != nil || !owned {
		return deliveryResult{}, false, err
	}
	result, err := reconcilePersonalSlot(ctx, conn, agent, r, false)
	if err != nil {
		return deliveryResult{Revision: r.Revision}, true, err
	}
	return result, true, nil
}

// The caller holds the shared inbound and member locks, or the exclusive
// inbound lock and a member lock for this row. All personal sends use these
// same locks, so the receipt cannot be replaced during the exchange.
func reconcilePersonalSlot(ctx context.Context, conn *pgxpool.Conn, transport PersonalWithdrawal, r productaccess.PersonalReceipt, recovery bool) (deliveryResult, error) {
	if err := lockEntryDelivery(ctx, conn, r.NodeID); err != nil {
		return deliveryResult{}, err
	}
	current := false
	if r.ExpiresAt > time.Now().UnixMilli() {
		err := pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			check := r
			if r.Pending {
				recovering, err := productaccess.PersonalReceiptRecovering(ctx, tx, r)
				if err != nil {
					return fmt.Errorf("check personal recovery: %w", err)
				}
				if !recovering {
					return nil
				}
				// Recheck only the historical scope. Never publish this
				// temporary copy or promote the pending fence to an ACK.
				check.Pending = false
			}
			current = recheckPersonalSlot(ctx, tx, check, time.Now().UTC())
			return nil
		})
		// A read failure cannot make a blocked user eligible. Even if the
		// snapshot aborted, try a separate durable invalidation before revoke.
		current = err == nil && current && r.ExpiresAt > time.Now().UnixMilli()
	}
	// A queued NodeChange can follow the full push before the next sweep.
	// Keep the exact recovery fence hidden until a new command is confirmed.
	if current && r.Pending {
		return deliveryResult{State: "personal-pending", Revision: r.Revision}, nil
	}
	invalidate := func() (int64, error) {
		revision, err := sqlcgen.New(conn).NextMembershipRevision(ctx)
		if err != nil || revision <= r.Revision {
			return 0, errors.New("allocate personal membership fence")
		}
		if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			fence := productaccess.FencePersonalWithdrawal
			if recovery && current {
				fence = productaccess.InvalidatePersonalReceipt
			}
			if err := fence(ctx, tx, r.UserID, r.NodeID, revision); err != nil {
				return fmt.Errorf("invalidate personal membership: %w", err)
			}
			return nil
		}); err != nil {
			return 0, fmt.Errorf("commit personal membership fence: %w", err)
		}
		return revision, nil
	}
	// A full push may follow a cold start. The old receipt cannot prove
	// what is running now. Fence it without adding an ordinary user, so
	// the next personal sweep must send and confirm a fresh revision.
	if recovery && current {
		revision, err := invalidate()
		if err != nil {
			return deliveryResult{}, err
		}
		return deliveryResult{State: "personal-pending", Revision: revision}, nil
	}
	return settlePersonalSlot(r, current, invalidate, func(revision int64) error {
		if err := transport.RemoveUser(ctx, r.NodeID, r.UserID.String(), revision); err != nil {
			return fmt.Errorf("withdraw personal membership: %w", err)
		}
		return nil
	})
}

func recheckPersonalSlot(ctx context.Context, tx pgx.Tx, r productaccess.PersonalReceipt, now time.Time) bool {
	ordinary, err := subscribers.DesiredNodeMembership(ctx, tx, r.UserID, r.NodeID, now)
	if err != nil || ordinary == nil || ordinary.Action != subscribers.MembershipRemove || ordinary.Add != nil || ordinary.CascadeAdd != nil {
		return false
	}
	grant, err := subscribers.PersonalSourceGrant(ctx, tx, r.UserID, r.BindingID, r.NodeID, now)
	if err != nil {
		return false
	}
	identity, err := subscribers.PersonalSourceIdentity(ctx, tx, r.UserID, now)
	if err != nil || identity != r.XrayUUID {
		return false
	}
	supported, multi, err := fleet.SourceCapabilities(ctx, tx, r.NodeID)
	if err != nil || !supported || (productaccess.IsSharedTicket(grant.LeaseID) && !multi) {
		return false
	}
	inventory := addressinventory.New(tx)
	snapshot, err := inventory.VerifiedSnapshot(ctx, r.NodeID, now)
	if err != nil {
		return false
	}
	var source exitrights.PersonalSource
	if productaccess.IsSharedTicket(grant.LeaseID) {
		source, err = ResolveSharedTicket(ctx, tx, grant, r.BindingID, r.NodeID, snapshot, now)
	} else {
		source, err = exitrights.ResolvePersonalSource(ctx, tx, grant.LeaseID, grant.LeaseVersion, grant.ProductID, r.UserID, r.NodeID, snapshot, now)
	}
	if err != nil {
		return false
	}
	stored, found, err := inventory.Read(ctx, r.NodeID, now)
	if err != nil || !found || stored.ObservedAt != snapshot.ObservedAt || stored.Generation != snapshot.Generation ||
		stored.Revision != snapshot.Revision || len(stored.Addresses) != len(snapshot.Addresses) {
		return false
	}
	policy, err := productaccess.Load(ctx, tx)
	return err == nil && currentPersonalSlot(r, grant, policy, identity, source, stored, now, multi)
}

func personalReceiptFor(ctx context.Context, conn *pgxpool.Conn, user, node uuid.UUID) (productaccess.PersonalReceipt, bool, error) {
	rows, err := productaccess.ListPersonalReceipts(ctx, conn)
	if err != nil {
		return productaccess.PersonalReceipt{}, false, fmt.Errorf("read personal membership: %w", err)
	}
	for _, r := range rows {
		if r.UserID == user && r.NodeID == node {
			return r, true, nil
		}
	}
	return productaccess.PersonalReceipt{}, false, nil
}

var errPeerGrantChanged = errors.New("peer grant changed during reservation")

// Only a normal membership change may reserve missing addresses. Epoch-bound
// restores reread existing grants and must never claim a released entry.
func (w *nodeWorker) prepareNodeMembership(ctx context.Context, conn *pgxpool.Conn, user, node uuid.UUID) (*subscribers.MembershipTarget, error) {
	target, err := readDeliveryTarget(ctx, conn, user, node)
	if err != nil || target == nil || len(target.AWGRequests) == 0 {
		return target, err
	}

	// Each generation commits independently. Contention or an invalid legacy
	// row in one pool must not prevent convergence of another binding.
	for _, request := range target.AWGRequests {
		err := pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			if err := sqlcgen.New(tx).LimitPeerPreparationWait(ctx); err != nil {
				return fmt.Errorf("bound peer reservation: %w", err)
			}
			peers, err := subscribers.AllocateAWGPeers(ctx, tx, user, []subscribers.AWGPeerRequest{request})
			if err != nil {
				return fmt.Errorf("reserve peer address: %w", err)
			}
			if peers[request.ProfileID].State != subscribers.AWGPeerReady {
				return nil
			}
			// Waiting on a profile or a competing insert may outlive this
			// subscriber's grant. Validate the provisional row before commit.
			current, err := subscribers.DesiredNodeMembership(ctx, tx, user, node, time.Now())
			if err != nil {
				return fmt.Errorf("recheck peer grant: %w", err)
			}
			if !current.HasAWGPeer(request) {
				return errPeerGrantChanged
			}
			// The projection above spans several reads at Read Committed.
			// Authorize the reservation in one statement after all waits.
			allowed, err := subscribers.CanCommitAWGPeer(ctx, tx, user, node, request.ProfileID)
			if err != nil {
				return fmt.Errorf("authorize peer reservation: %w", err)
			}
			if !allowed {
				return errPeerGrantChanged
			}
			return nil
		})
		if err != nil && !errors.Is(err, errPeerGrantChanged) {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("peer preparation interrupted: %w", ctx.Err())
			}
			// Database errors may contain subscriber data. The receipt below
			// records only the independently confirmed scope and pending state.
			w.logger.WarnContext(ctx, "Peer address reservation failed, checking current membership")
		}
	}
	// A reservation is not a grant. Recheck eligibility, bindings, subnet
	// and committed peers together after every outcome, including rollback.
	return readDeliveryTarget(ctx, conn, user, node)
}

func readDeliveryTarget(ctx context.Context, conn *pgxpool.Conn, user, node uuid.UUID) (*subscribers.MembershipTarget, error) {
	var target *subscribers.MembershipTarget
	err := pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		target, err = subscribers.DesiredNodeMembership(ctx, tx, user, node, time.Now())
		if err != nil {
			return fmt.Errorf("read desired membership: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read delivery snapshot: %w", err)
	}
	return target, nil
}

func lockMemberDelivery(ctx context.Context, conn *pgxpool.Conn, user, node uuid.UUID) error {
	queries := sqlcgen.New(conn)
	pair := "iceslab.membership-node:" + user.String() + ":" + node.String()
	locked, err := queries.TryMembershipDeliveryLock(ctx, pair)
	if err != nil {
		return fmt.Errorf("lock node delivery: %w", err)
	}
	if !locked {
		return fmt.Errorf("delivery in progress: %w", river.JobSnooze(time.Second))
	}
	locked, err = queries.TryMembershipReadLock(ctx, subscribers.MembershipLockName(user))
	if err != nil {
		return fmt.Errorf("lock subscriber membership: %w", err)
	}
	if !locked {
		return fmt.Errorf("membership edit in progress: %w", river.JobSnooze(time.Second))
	}
	return nil
}

func deliverTarget(ctx context.Context, conn *pgxpool.Conn, job *river.Job[NodeChange], transport *fleet.UserTransport, target *subscribers.MembershipTarget) error {
	if target == nil {
		return completeNode(ctx, conn, job, deliveryResult{State: "node-inactive"})
	}
	user, node := job.Args.UserID, job.Args.NodeID
	// Converge to the provable scope before waiting for any missing grant.
	// Waiting first could leave the user's former binding active indefinitely.
	action := target.Action
	var awaiting subscribers.MembershipAction
	switch target.Action {
	case subscribers.MembershipWaitFirstPush, subscribers.MembershipNeedsAWG, subscribers.MembershipNeedsCascadePush:
		awaiting = target.Action
		action = subscribers.MembershipRemove
		if target.Add != nil {
			action = subscribers.MembershipAdd
		}
	case subscribers.MembershipAdd:
		if target.Add == nil {
			return errors.New("missing scoped membership")
		}
	case subscribers.MembershipRemove:
	default:
		return errors.New("unknown membership action")
	}

	// Fence requests that outlive their HTTP call or a worker crash. A fresh
	// revision describes this attempt's freshly read state, not the job's age.
	revision, err := sqlcgen.New(conn).NextMembershipRevision(ctx)
	if err != nil {
		return fmt.Errorf("allocate delivery revision: %w", err)
	}
	if action == subscribers.MembershipRemove {
		err = transport.RemoveUser(ctx, node, user.String(), revision)
	} else {
		err = transport.AddUser(ctx, node, *target.Add, revision)
		if errors.Is(err, fleet.ErrAgentAWGUnsupported) || errors.Is(err, fleet.ErrAgentAWGCheckUnavailable) {
			// The versioned endpoint could not confirm this grant. Withdraw
			// the former scope on the compatible endpoint while it is pending.
			unavailable := errors.Is(err, fleet.ErrAgentAWGCheckUnavailable)
			revision, err = sqlcgen.New(conn).NextMembershipRevision(ctx)
			if err != nil {
				return fmt.Errorf("allocate AWG withdrawal revision: %w", err)
			}
			if err = transport.RemoveUser(ctx, node, user.String(), revision); err == nil || errors.Is(err, fleet.ErrAgentLegacyReceipt) {
				if unavailable {
					return waitDelivery(ctx, "agent-unconfirmed", revision, 15*time.Second)
				}
				return waitDelivery(ctx, "agent-unsupported", revision, time.Minute)
			}
		} else if errors.Is(err, fleet.ErrAgentEntryStateConflict) {
			// The DB already describes a direct node, but the agent still
			// owns the old cascade. Withdraw its former, possibly wider
			// scope until the full-push owner has taken the node back.
			awaiting = subscribers.MembershipNeedsCascadePush
			action = subscribers.MembershipRemove
			revision, err = sqlcgen.New(conn).NextMembershipRevision(ctx)
			if err != nil {
				return fmt.Errorf("allocate entry withdrawal revision: %w", err)
			}
			err = transport.RemoveUser(ctx, node, user.String(), revision)
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("delivery interrupted: %w", river.JobSnooze(0))
		}
		if errors.Is(err, fleet.ErrAgentUnsupported) || errors.Is(err, fleet.ErrAgentLegacyReceipt) {
			return waitDelivery(ctx, "agent-unsupported", revision, time.Minute)
		}
		if errors.Is(err, fleet.ErrAgentUnavailable) || errors.Is(err, fleet.ErrAgentUnconfirmed) || errors.Is(err, context.DeadlineExceeded) {
			return waitDelivery(ctx, "agent-unconfirmed", revision, 15*time.Second)
		}
		return fmt.Errorf("send node membership: %w", err)
	}
	if awaiting != "" {
		// This receipt confirms only the interim scope; the job must remain live.
		result := deliveryResult{State: "awaiting-preparation", Awaiting: string(awaiting), Action: string(action), Revision: revision}
		if err := result.record(ctx); err != nil {
			return err
		}
		return fmt.Errorf("await %s after scoped delivery: %w", awaiting, river.JobSnooze(time.Minute))
	}
	return completeNode(ctx, conn, job, deliveryResult{State: "acknowledged", Action: string(action), Revision: revision})
}

// An entry drawing includes other subscribers' routes. Serialize deliveries for
// the node before reading its live state and the database snapshot. Work holds
// this session lock through the durable River receipt.
func reconcileEntry(ctx context.Context, conn *pgxpool.Conn, job *river.Job[NodeChange], transport *fleet.UserTransport) error {
	node := job.Args.NodeID
	if err := lockEntryDelivery(ctx, conn, node); err != nil {
		return err
	}

	// An old agent, a changed base or an ambiguous ACK all require withdrawal
	// of the former grant. The fresh remove revision fences any delayed add.
	withdraw := func() error {
		if ctx.Err() != nil {
			return fmt.Errorf("entry delivery interrupted: %w", river.JobSnooze(0))
		}
		return deliverTarget(ctx, conn, job, transport, &subscribers.MembershipTarget{
			NodeID: node, Action: subscribers.MembershipNeedsCascadePush,
		})
	}
	expected, err := transport.EntryState(ctx, node)
	if err != nil {
		return withdraw()
	}
	target, drawing, err := readEntrySnapshot(ctx, conn, job.Args.UserID, node)
	if err != nil {
		return withdraw()
	}
	if target == nil || target.Action == subscribers.MembershipRemove {
		return deliverTarget(ctx, conn, job, transport, target)
	}
	if drawing == nil || target.CascadeAdd == nil {
		return withdraw()
	}
	result, err := applyEntryGrant(ctx, conn, transport, target, drawing, expected, "")
	if errors.Is(err, fleet.ErrAgentLegacyReceipt) {
		// The old handler accepted this scope. Retry the missing live check
		// without taking working entry routes away from the subscriber.
		return waitDelivery(ctx, "agent-unsupported", result.Revision, time.Minute)
	}
	if err != nil {
		return withdraw()
	}
	return finishEntryGrant(ctx, conn, job, result)
}

func lockEntryDelivery(ctx context.Context, conn *pgxpool.Conn, node uuid.UUID) error {
	queries := sqlcgen.New(conn)
	locked, err := queries.TryMembershipDeliveryLock(ctx, "iceslab.membership-entry:"+node.String())
	if err != nil {
		return fmt.Errorf("lock entry delivery: %w", err)
	}
	if !locked {
		return fmt.Errorf("entry delivery in progress: %w", river.JobSnooze(time.Second))
	}
	return nil
}

func applyEntryGrant(ctx context.Context, conn *pgxpool.Conn, transport *fleet.UserTransport, target *subscribers.MembershipTarget, drawing *wire.EntryDrawing, expected, epoch string) (deliveryResult, error) {
	digest, err := wire.EntryDrawingDigest(*drawing)
	if err != nil {
		return deliveryResult{}, fmt.Errorf("digest entry drawing: %w", err)
	}
	revision, err := sqlcgen.New(conn).NextMembershipRevision(ctx)
	if err != nil {
		return deliveryResult{}, fmt.Errorf("allocate entry revision: %w", err)
	}
	if epoch == "" {
		err = transport.AddEntryUser(ctx, target.NodeID, *target.CascadeAdd, revision, expected, *drawing, digest)
	} else {
		err = transport.RestoreEntryUser(ctx, target.NodeID, *target.CascadeAdd, revision, expected, *drawing, digest, epoch)
	}
	if err != nil {
		return deliveryResult{Revision: revision}, fmt.Errorf("apply entry grant: %w", err)
	}
	result := deliveryResult{State: "acknowledged", Action: string(subscribers.MembershipAdd), Revision: revision, DrawingDigest: digest}
	if target.Action == subscribers.MembershipNeedsAWG {
		result.State = "awaiting-preparation"
		result.Awaiting = string(target.Action)
	}
	return result, nil
}

func finishEntryGrant[T river.JobArgs](ctx context.Context, conn *pgxpool.Conn, job *river.Job[T], result deliveryResult) error {
	if result.Awaiting != "" {
		if err := result.record(ctx); err != nil {
			return err
		}
		return fmt.Errorf("await peer allocation: %w", river.JobSnooze(time.Minute))
	}
	return completeNode(ctx, conn, job, result)
}

// A restore is tied to one process and ownership interval. It may reapply a
// current grant in that interval only. It never claims a released entry and
// never sends an unconditional add or remove on an ambiguous response.
type entryRestoreWorker struct {
	river.WorkerDefaults[entryRestore]
	pool *pgxpool.Pool
}

func (w *entryRestoreWorker) Work(ctx context.Context, job *river.Job[entryRestore]) error {
	user, node, epoch := job.Args.UserID, job.Args.NodeID, job.Args.Epoch
	conn, err := w.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("await entry recovery connection: %w", river.JobSnooze(15*time.Second))
	}
	defer releaseLocks(conn)
	if err := lockInboundDelivery(ctx, conn, node, false); err != nil {
		return err
	}
	if err := lockMemberDelivery(ctx, conn, user, node); err != nil {
		return err
	}
	if err := lockEntryDelivery(ctx, conn, node); err != nil {
		return err
	}
	transport := fleet.NewUserTransport(fleet.NewNodes(conn))
	defer transport.CloseIdleConnections()
	current, owned, err := transport.EntryRosterEpoch(ctx, node)
	if err != nil {
		return waitRestore(ctx)
	}
	if !owned || current != epoch {
		return completeNode(ctx, conn, job, deliveryResult{State: "ownership-changed"})
	}
	expected, err := transport.EntryState(ctx, node)
	if err != nil {
		return waitRestore(ctx)
	}
	target, drawing, err := readEntrySnapshot(ctx, conn, user, node)
	if err != nil {
		return waitRestore(ctx)
	}
	if target == nil || target.Action == subscribers.MembershipRemove || target.Action == subscribers.MembershipAdd {
		return completeNode(ctx, conn, job, deliveryResult{State: "restore-not-required"})
	}
	if target.CascadeAdd == nil || drawing == nil {
		return waitRestore(ctx)
	}
	// An epoch restore may not withdraw an unrelated source or replace it
	// with an ordinary grant. Let the personal worker settle ownership.
	if _, owned, err := personalReceiptFor(ctx, conn, user, node); err != nil || owned {
		return waitRestore(ctx)
	}
	result, err := applyEntryGrant(ctx, conn, transport, target, drawing, expected, epoch)
	if err != nil {
		return waitRestore(ctx)
	}
	return finishEntryGrant(ctx, conn, job, result)
}

func waitRestore(ctx context.Context) error {
	if ctx.Err() != nil {
		return fmt.Errorf("entry recovery interrupted: %w", river.JobSnooze(0))
	}
	return fmt.Errorf("await live entry in recovery generation: %w", river.JobSnooze(15*time.Second))
}

// Read after the agent's preflight so that a competing full push invalidates
// the CAS, even when it reuses the same outbound tags. Credentials and the
// node-wide ACL come from the same repeatable-read snapshot.
func readEntrySnapshot(ctx context.Context, conn *pgxpool.Conn, user, node uuid.UUID) (*subscribers.MembershipTarget, *wire.EntryDrawing, error) {
	var target *subscribers.MembershipTarget
	var drawing *wire.EntryDrawing
	err := pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		asOf := time.Now()
		target, err = subscribers.DesiredNodeMembership(ctx, tx, user, node, asOf)
		if err != nil {
			return fmt.Errorf("read entry subscriber: %w", err)
		}
		if target != nil && target.CascadeAdd != nil {
			drawing, err = provision.NewEntryDrawings(tx).Of(ctx, node, asOf)
			if err != nil {
				return fmt.Errorf("read node drawing: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("read entry snapshot: %w", err)
	}
	return target, drawing, nil
}

// Release the unique slot durably before allowing the next writer to commit.
// JobCompleteTx merges the output recorded in this worker context.
func completeNode[T river.JobArgs](ctx context.Context, conn *pgxpool.Conn, job *river.Job[T], result deliveryResult) error {
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		return finishDeliveryTx(ctx, tx, job, result)
	}); err != nil {
		return fmt.Errorf("commit node delivery: %w", err)
	}
	return nil
}

func finishDeliveryTx[T river.JobArgs](ctx context.Context, tx pgx.Tx, job *river.Job[T], result deliveryResult) error {
	client := river.ClientFromContext[pgx.Tx](ctx)
	if _, err := client.JobUpdateTx(ctx, tx, job.ID, &river.JobUpdateParams{Output: result}); err != nil {
		return fmt.Errorf("record confirmed node delivery: %w", err)
	}
	if _, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job); err != nil {
		return fmt.Errorf("complete node delivery: %w", err)
	}
	return nil
}

type deliveryResult struct {
	State         string `json:"state"`
	Action        string `json:"action,omitempty"`
	Awaiting      string `json:"awaiting,omitempty"`
	Revision      int64  `json:"revision,omitempty"`
	DrawingDigest string `json:"drawingDigest,omitempty"`
}

func (r deliveryResult) record(ctx context.Context) error {
	if err := river.RecordOutput(ctx, r); err != nil {
		return fmt.Errorf("record delivery result: %w", err)
	}
	return nil
}

// Keep pending delivery visible through reboots and prolonged node outages.
// Only the authenticated response to this revision can mark it acknowledged.
func waitDelivery(ctx context.Context, state string, revision int64, delay time.Duration) error {
	if err := (deliveryResult{State: state, Revision: revision}).record(ctx); err != nil {
		return err
	}
	return fmt.Errorf("delivery awaiting %s: %w", state, river.JobSnooze(delay))
}

const (
	entryRosterQueue    = "memberships_entry_roster"
	entryRosterInterval = 30 * time.Second
)

func entryRosterPeriodic() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(entryRosterInterval),
		func() (river.JobArgs, *river.InsertOpts) {
			opts := liveNodeJobOptions()
			opts.Queue = entryRosterQueue
			return entryRosterSweep{}, &opts
		},
		&river.PeriodicJobOpts{ID: "membership-entry-roster", RunOnStart: true},
	)
}

type entryRosterSweeper struct {
	river.WorkerDefaults[entryRosterSweep]
	pool *pgxpool.Pool
}

func (w *entryRosterSweeper) Work(ctx context.Context, job *river.Job[entryRosterSweep]) error {
	client := river.ClientFromContext[pgx.Tx](ctx)
	err := pgx.BeginTxFunc(ctx, w.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		ids, err := fleet.NewNodes(tx).MembershipNodeIDs(ctx)
		if err != nil {
			return fmt.Errorf("list roster recovery nodes: %w", err)
		}
		entries, err := topology.NewReader(tx).MembershipCascadeEntries(ctx, ids)
		if err != nil {
			return fmt.Errorf("list roster recovery entries: %w", err)
		}
		opts := liveNodeJobOptions()
		opts.Queue = entryRosterQueue
		jobs := make([]river.InsertManyParams, 0, len(entries))
		for _, node := range entries {
			native, err := isRosterRecoveryEntry(ctx, tx, node)
			if err != nil {
				return err
			}
			if native {
				jobs = append(jobs, river.InsertManyParams{
					Args: entryRosterProbe{NodeID: node}, InsertOpts: &opts,
				})
			}
		}
		if len(jobs) != 0 {
			if _, err := client.InsertManyTx(ctx, tx, jobs); err != nil {
				return fmt.Errorf("enqueue entry roster probes: %w", err)
			}
		}
		if _, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job); err != nil {
			return fmt.Errorf("complete roster sweep: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("commit entry roster sweep: %w", err)
	}
	return nil
}

func isRosterRecoveryEntry(ctx context.Context, tx pgx.Tx, node uuid.UUID) (bool, error) {
	nodes, err := fleet.NewNodes(tx).MembershipNodes(ctx, &node)
	if err != nil {
		return false, fmt.Errorf("read roster entry node: %w", err)
	}
	if len(nodes) == 0 {
		return false, nil
	}
	graph, err := topology.NewReader(tx).ChainTopologyOf(ctx, node)
	if err != nil {
		return false, fmt.Errorf("read roster entry topology: %w", err)
	}
	if graph == nil || !slices.ContainsFunc(graph.Positions, func(p topology.ChainPosition) bool {
		return p.Position == 0 && (p.EntryProtocol == nil || *p.EntryProtocol == "xray") && slices.Contains(p.NodeIDs, node)
	}) {
		return false, nil
	}
	bindings, err := catalog.NewPushed(tx).Bindings(ctx, node)
	if err != nil {
		return false, fmt.Errorf("read roster entry bindings: %w", err)
	}
	return slices.ContainsFunc(bindings, func(b catalog.PushedBinding) bool {
		return b.Protocol == "xray" && (b.Engine == nil || *b.Engine == "" || *b.Engine == "xray")
	}), nil
}

type entryRosterProbeWorker struct {
	river.WorkerDefaults[entryRosterProbe]
	pool *pgxpool.Pool
}

func (w *entryRosterProbeWorker) NextRetry(*river.Job[entryRosterProbe]) time.Time {
	return time.Now().Add(entryRosterInterval)
}

func (w *entryRosterProbeWorker) Work(ctx context.Context, job *river.Job[entryRosterProbe]) error {
	node := job.Args.NodeID
	conn, err := w.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire roster recovery connection: %w", err)
	}
	defer releaseLocks(conn)
	locked, err := sqlcgen.New(conn).TryMembershipDeliveryLock(ctx, "iceslab.membership-entry:"+node.String())
	if err != nil {
		return fmt.Errorf("lock entry roster recovery: %w", err)
	}
	if !locked {
		return fmt.Errorf("entry roster in use: %w", river.JobSnooze(2*time.Second))
	}
	// Never hold a SQL transaction across the agent call. Sharing the existing
	// entry lock prevents two probes from checkpointing out-of-order epochs,
	// and a running entry child cannot publish an older receipt after recovery.
	transport := fleet.NewUserTransport(fleet.NewNodes(conn))
	defer transport.CloseIdleConnections()
	epoch, owned, err := transport.EntryRosterEpoch(ctx, node)
	if err != nil {
		return fmt.Errorf("probe entry roster epoch: %w", err)
	}

	client := river.ClientFromContext[pgx.Tx](ctx)
	err = pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		if err := recoverEntryRoster(ctx, tx, client, node, epoch, owned); err != nil {
			return err
		}
		if _, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job); err != nil {
			return fmt.Errorf("complete entry roster probe: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("commit entry roster probe: %w", err)
	}
	return nil
}

func recoverEntryRoster(ctx context.Context, tx pgx.Tx, client *river.Client[pgx.Tx], node uuid.UUID, epoch string, owned bool) error {
	q := sqlcgen.New(tx)
	if !owned {
		if err := q.ForgetEntryRosterEpoch(ctx, node); err != nil {
			return fmt.Errorf("clear entry roster checkpoint: %w", err)
		}
		return nil
	}
	saved, err := q.EntryRosterEpoch(ctx, node)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read entry roster checkpoint: %w", err)
	}
	if saved == epoch {
		return nil
	}
	native, err := isRosterRecoveryEntry(ctx, tx, node)
	if err != nil || !native {
		return err
	}
	roster, err := subscribers.NodeAdmissionsInTx(ctx, tx, node, time.Now())
	if err != nil {
		return fmt.Errorf("read entry recovery roster: %w", err)
	}
	opts := liveNodeJobOptions()
	opts.Queue = entryRosterQueue
	jobs := make([]river.InsertManyParams, 0, len(roster))
	for _, member := range roster {
		if len(member.InboundIDs) != 0 {
			jobs = append(jobs, river.InsertManyParams{
				Args: entryRestore{UserID: member.UserID, NodeID: node, Epoch: epoch}, InsertOpts: &opts,
			})
		}
	}
	for chunk := range slices.Chunk(jobs, 500) {
		if _, err := client.InsertManyTx(ctx, tx, chunk); err != nil {
			return fmt.Errorf("enqueue entry roster members: %w", err)
		}
	}
	if err := q.RememberEntryRosterEpoch(ctx, sqlcgen.RememberEntryRosterEpochParams{NodeID: node, Epoch: epoch}); err != nil {
		return fmt.Errorf("save entry roster checkpoint: %w", err)
	}
	return nil
}

const inboundSyncQueue = "inbound_sync"

type inboundSync struct {
	NodeID            uuid.UUID `json:"nodeId"`
	RequestedRevision int64     `json:"requestedRevision"`
}

func (inboundSync) Kind() string { return "apply_node_inbounds" }

// EnqueueInboundSync records this node's desired revision and its River job
// in the caller's transaction. The caller must roll back on error.
func (q *Queue) EnqueueInboundSync(ctx context.Context, tx pgx.Tx, node uuid.UUID) error {
	revision, err := sqlcgen.New(tx).BumpInboundRevision(ctx, node)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("record new desired inbound revision: %w", err)
	}
	_, err = q.client.InsertTx(ctx, tx, inboundSync{NodeID: node, RequestedRevision: revision}, &river.InsertOpts{
		Queue: inboundSyncQueue, MaxAttempts: 3, UniqueOpts: river.UniqueOpts{ByArgs: true},
	})
	if err != nil {
		return fmt.Errorf("queue desired inbound revision: %w", err)
	}
	return nil
}

// EnqueueExistingInboundSync retries an already-recorded desired revision
// without incrementing it. Health polling calls this only while the node is
// reachable and its desired revision is still ahead of the applied revision.
func (q *Queue) EnqueueExistingInboundSync(ctx context.Context, tx pgx.Tx, node uuid.UUID, revision int64) error {
	if revision <= 0 {
		return nil
	}
	opts := liveNodeJobOptions()
	opts.Queue = inboundSyncQueue
	opts.MaxAttempts = 3
	_, err := q.client.InsertTx(ctx, tx, inboundSync{NodeID: node, RequestedRevision: revision}, &opts)
	if err != nil {
		return fmt.Errorf("queue existing desired inbound revision: %w", err)
	}
	return nil
}

// Normal membership and epoch recovery take a shared lock before subscriber
// locks. A full push holds the exclusive side through the final receipt.
func lockInboundDelivery(ctx context.Context, conn *pgxpool.Conn, node uuid.UUID, exclusive bool) error {
	key := "iceslab.inbound-sync:" + node.String()
	queries := sqlcgen.New(conn)
	lock := queries.TryMembershipReadLock
	if exclusive {
		lock = queries.TryMembershipDeliveryLock
	}
	acquired, err := lock(ctx, key)
	if err != nil {
		return fmt.Errorf("lock inbound delivery: %w", err)
	}
	if !acquired {
		return fmt.Errorf("another node delivery is in progress: %w", river.JobSnooze(time.Second))
	}
	return nil
}

type inboundSyncWorker struct {
	river.WorkerDefaults[inboundSync]
	pool *pgxpool.Pool
}

func (*inboundSyncWorker) Timeout(*river.Job[inboundSync]) time.Duration {
	return 4 * time.Minute
}

type inboundSnapshot struct {
	geo      *routing.GeoManifest
	revision int64
	built    time.Time
	request  *wire.ApplyInboundsRequest
	address  string
}

func readInboundSnapshot(ctx context.Context, conn *pgxpool.Conn, node uuid.UUID, requested int64) (inboundSnapshot, error) {
	var snap inboundSnapshot
	err := pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		snap.built = time.Now().UTC().Truncate(time.Millisecond)
		states, err := provision.NewPushes(tx).Of(ctx, []uuid.UUID{node})
		if err != nil {
			return fmt.Errorf("read desired inbound revision: %w", err)
		}
		state, exists := states[node]
		snap.revision = state.Desired
		if state.ConfigChangedAt != nil && state.ConfigChangedAt.After(snap.built) {
			snap.built = *state.ConfigChangedAt
		}
		if !exists || state.Applied >= state.Desired || state.Desired > requested {
			return nil
		}
		facts, found, err := fleet.NewNodes(tx).RenderFacts(ctx, node)
		if err != nil {
			return fmt.Errorf("load target from inbound snapshot: %w", err)
		}
		if !found || facts.Deleted || facts.Status == "disabled" {
			return nil
		}
		snap.address = facts.Address
		snap.request, err = provision.InboundRequest(ctx, tx, node, snap.built)
		if err != nil {
			return fmt.Errorf("read native inbound configuration: %w", err)
		}
		if snap.request == nil {
			return nil
		}
		data, err := json.Marshal(snap.request)
		if err != nil {
			return fmt.Errorf("encode inbound snapshot: %w", err)
		}
		refs, err := renderedGeoRefs(data)
		if err != nil {
			return errGeoAssetSync
		}
		snap.geo, err = resolveGeoManifest(ctx, tx, node, refs)
		if err != nil {
			return errGeoAssetSync
		}
		return nil
	})
	if err != nil {
		return snap, fmt.Errorf("read inbound snapshot: %w", err)
	}
	return snap, nil
}

func (w *inboundSyncWorker) Work(ctx context.Context, job *river.Job[inboundSync]) error {
	err := w.deliver(ctx, job)
	if ctx.Err() != nil {
		return fmt.Errorf("inbound delivery interrupted: %w", river.JobSnooze(0))
	}
	var failure inboundFailure
	if job.Attempt >= job.MaxAttempts && errors.As(err, &failure) {
		// After the normal retries, reconcile periodically without
		// restarting an unchanged refusing agent every poll.
		return fmt.Errorf("%s: %w", failure.Error(), river.JobSnooze(time.Hour))
	}
	return err
}

func (w *inboundSyncWorker) deliver(ctx context.Context, job *river.Job[inboundSync]) error {
	node := job.Args.NodeID
	conn, err := w.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire inbound delivery connection: %w", err)
	}
	defer releaseLocks(conn)
	if err := lockInboundDelivery(ctx, conn, node, true); err != nil {
		return err
	}
	snap, err := readInboundSnapshot(ctx, conn, node, job.Args.RequestedRevision)
	if provision.MissingNodeChainSecret(err, node) {
		// The first read-only snapshot has closed. A concurrent initializer
		// may have won, so render again from the persisted value.
		if err = provision.EnsureNodeChainSecret(ctx, conn, node); err == nil {
			snap, err = readInboundSnapshot(ctx, conn, node, job.Args.RequestedRevision)
		}
	}
	if errors.Is(err, errGeoAssetSync) {
		return failInbound(ctx, conn, node, snap.revision, "geo-preparation", "Geo assets require confirmed preparation")
	}
	if err != nil {
		return failInbound(ctx, conn, node, snap.revision, "render-unavailable", "Unable to prepare native inbound configuration")
	}
	if snap.request == nil {
		state := "inactive-or-current"
		if snap.revision > job.Args.RequestedRevision {
			state = "superseded"
		}
		return completeNode(ctx, conn, job, deliveryResult{State: state, Revision: snap.revision})
	}
	transport, err := fleet.NewInboundTransport(ctx, fleet.NewNodes(conn), node, snap.address)
	if err != nil {
		return failInbound(ctx, conn, node, snap.revision, "agent-unavailable", "Cannot reach the registered node identity")
	}
	defer transport.CloseIdleConnections()
	epoch, owned, err := transport.EntryRosterEpoch(ctx, node)
	if err != nil {
		return failInbound(ctx, conn, node, snap.revision, "ownership-unconfirmed", "Unable to confirm node entry ownership")
	}
	if owned {
		return failInbound(ctx, conn, node, snap.revision, "entry-owned", "Native entry requires ownership-preserving reconciliation or explicit handback")
	}
	if snap.geo != nil {
		sets := routing.NewGeoSets(nil).WithDB(conn)
		if err := SyncGeoAssets(ctx, transport, node, snap.geo.Files, sets.Payload); err != nil {
			return failInbound(ctx, conn, node, snap.revision, "geo-preparation", "Geo assets require confirmed preparation")
		}
		// No database snapshot is held during upload. Validate the target and
		// the full selected files again before applying the prepared drawing.
		latest, err := readInboundSnapshot(ctx, conn, node, job.Args.RequestedRevision)
		if err != nil || latest.request == nil || latest.revision != snap.revision || latest.address != snap.address || latest.geo == nil || !slices.Equal(latest.geo.Files, snap.geo.Files) {
			return failInbound(ctx, conn, node, snap.revision, "geo-preparation", "Geo delivery snapshot changed")
		}
		snap = latest
		geo := &wire.NodeGeo{Version: snap.geo.Version, Files: make([]wire.NodeGeoFile, 0, len(snap.geo.Files))}
		for _, f := range snap.geo.Files {
			geo.Files = append(geo.Files, wire.NodeGeoFile{Name: f.Name, Sha256: f.Sha256, Size: int64(f.Size), Reader: f.Reader})
		}
		snap.request.Geo = geo
	}
	proofTransport := fleet.NewUserTransport(fleet.NewNodes(conn))
	defer proofTransport.CloseIdleConnections()
	if proof, err := provision.GREDrawingProof(ctx, conn, proofTransport, node, snap.request); err != nil {
		return failInbound(ctx, conn, node, snap.revision, "gre-proof", "GRE drawing proof is no longer current")
	} else if proof != nil {
		if err := transport.AdmitGREProof(ctx, node, *proof, proof.Drawing.ValidUntil); err != nil {
			return failInbound(ctx, conn, node, snap.revision, "gre-proof", "Agent did not confirm the GRE drawing proof")
		}
	}
	ack, err := transport.ApplyInbounds(ctx, node, *snap.request)
	switch {
	case errors.Is(err, fleet.ErrInboundGeo):
		return failInbound(ctx, conn, node, snap.revision, "geo-preparation", "Agent did not confirm the required Geo assets")
	case errors.Is(err, fleet.ErrInboundOwnership):
		return failInbound(ctx, conn, node, snap.revision, "entry-owned", "Agent refused an inbound change while holding its entry drawing")
	case errors.Is(err, fleet.ErrInboundAdapterFailed):
		return failInbound(ctx, conn, node, snap.revision, "adapter-failed", "Agent did not confirm all inbound adapters")
	case err != nil:
		return failInbound(ctx, conn, node, snap.revision, "agent-unconfirmed", "Agent did not confirm the inbound configuration")
	case ack.RetirementPending:
		if ack.Confirmed != nil {
			_ = deliverInboundRoster(ctx, conn, transport, node, snap.revision, ack.Confirmed)
		}
		return failInbound(ctx, conn, node, snap.revision, "awg-retirement-pending", "WireGuard retirement is awaiting confirmation")
	case ack.Skipped != 0:
		return failInbound(ctx, conn, node, snap.revision, "adapter-skipped", "Agent skipped one or more inbound adapters")
	}
	current, nowOwned, err := transport.EntryRosterEpoch(ctx, node)
	if err != nil || nowOwned || current != epoch {
		return failInbound(ctx, conn, node, snap.revision, "ownership-unconfirmed", "Agent ownership or boot epoch changed during the push")
	}
	if len(snap.request.Inbounds) > 0 {
		if err := deliverInboundRoster(ctx, conn, transport, node, snap.revision, nil); err != nil {
			return failInbound(ctx, conn, node, snap.revision, "roster-unconfirmed", "Agent did not confirm the complete inbound roster")
		}
		after, owned, err := transport.EntryRosterEpoch(ctx, node)
		if err != nil || owned || after != epoch {
			return failInbound(ctx, conn, node, snap.revision, "ownership-unconfirmed", "Agent ownership or boot epoch changed during roster delivery")
		}
	}
	return confirmInbound(ctx, conn, job, snap, ack.RetirementGeneration)
}

func failInbound(ctx context.Context, conn *pgxpool.Conn, node uuid.UUID, rev int64, code, message string) error {
	problem, err := json.Marshal(map[string]string{"at": time.Now().UTC().Format(time.RFC3339Nano), "message": message, "code": code})
	if err != nil {
		return errors.New("could not encode inbound delivery status")
	}
	if err := sqlcgen.New(conn).RefuseInboundRevision(ctx, sqlcgen.RefuseInboundRevisionParams{
		NodeID: node, Revision: rev, Problem: problem,
	}); err != nil {
		return errors.New("could not record inbound delivery status")
	}
	return inboundFailure(message)
}

type inboundFailure string

func (f inboundFailure) Error() string { return string(f) }

func confirmInbound(ctx context.Context, conn *pgxpool.Conn, job *river.Job[inboundSync], snap inboundSnapshot, generation uuid.UUID) error {
	err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		rows, err := sqlcgen.New(tx).ConfirmInboundRevision(ctx, sqlcgen.ConfirmInboundRevisionParams{
			NodeID: job.Args.NodeID, Revision: snap.revision, BuiltAt: snap.built,
		})
		if err != nil {
			return fmt.Errorf("store inbound confirmation: %w", err)
		}
		state := "acknowledged"
		if rows == 0 {
			state = "inactive-or-current"
		} else {
			// The on-node stop, the revision and the job outcome form one
			// receipt. A late confirmation cannot replace a newer receipt:
			// ConfirmInboundRevision only advances the locked node row.
			if generation != uuid.Nil && snap.request.Inbounds != nil && len(snap.request.Inbounds) == 0 {
				if err := sqlcgen.New(tx).RecordInboundRetirement(ctx, sqlcgen.RecordInboundRetirementParams{
					NodeID: job.Args.NodeID, Revision: snap.revision, Target: snap.address, BuiltAt: snap.built, Generation: generation,
				}); err != nil {
					return fmt.Errorf("store inbound retirement: %w", err)
				}
			}
			var chainSent *time.Time
			if snap.request.Chain != nil {
				chainSent = new(time.Now().UTC().Truncate(time.Millisecond))
			}
			if err := fleet.NewNodes(tx).RecordInboundChain(ctx, job.Args.NodeID, chainSent); err != nil {
				return fmt.Errorf("store acknowledged chain state: %w", err)
			}
		}
		return finishDeliveryTx(ctx, tx, job, deliveryResult{State: state, Revision: snap.revision})
	})
	if err != nil {
		return fmt.Errorf("commit inbound confirmation: %w", err)
	}
	return nil
}

func readInboundRoster(ctx context.Context, conn *pgxpool.Conn, node uuid.UUID, revision int64) ([]subscribers.InboundRosterEntry, error) {
	var roster []subscribers.InboundRosterEntry
	err := pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		states, err := provision.NewPushes(tx).Of(ctx, []uuid.UUID{node})
		if err != nil {
			return fmt.Errorf("read roster revision: %w", err)
		}
		state, exists := states[node]
		if !exists || state.Desired != revision {
			return errors.New("node changed during inbound push")
		}
		facts, found, err := fleet.NewNodes(tx).RenderFacts(ctx, node)
		if err != nil {
			return fmt.Errorf("read roster node: %w", err)
		}
		if !found || facts.Deleted || facts.Status == "disabled" {
			return errors.New("node is no longer serving")
		}
		roster, err = subscribers.InboundRoster(ctx, tx, node, time.Now().UTC())
		if err != nil {
			return fmt.Errorf("read node roster: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read inbound roster snapshot: %w", err)
	}
	return roster, nil
}

// PersonalWithdrawal is the only agent operation permitted during cold
// recovery. A new source grant always comes from the personal worker.
type PersonalWithdrawal interface {
	RemoveUser(context.Context, uuid.UUID, string, int64) error
}

// RecoverPersonalRoster fences a node's old personal ACKs after a cold start
// outside a full inbound push. The full push uses the same recovery while
// retaining its exclusive lock across ordinary delivery and confirmation.
func RecoverPersonalRoster(ctx context.Context, pool *pgxpool.Pool, node uuid.UUID, agent PersonalWithdrawal) error {
	if pool == nil || node == uuid.Nil || agent == nil {
		return errors.New("invalid personal roster recovery scope")
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire personal roster connection: %w", err)
	}
	defer releaseLocks(conn)
	if err := lockInboundDelivery(ctx, conn, node, true); err != nil {
		return err
	}
	_, err = recoverPersonalRosterLocked(ctx, conn, node, agent)
	return err
}

// The caller owns the exclusive inbound lock. Include disabled users missing
// from the ordinary roster. Return the owner list even on a row failure so
// unrelated users can still receive their ordinary scopes.
func recoverPersonalRosterLocked(ctx context.Context, conn *pgxpool.Conn, node uuid.UUID, transport PersonalWithdrawal) ([]productaccess.PersonalReceipt, error) {
	personal, err := productaccess.ListPersonalReceipts(ctx, conn)
	if err != nil {
		return nil, fmt.Errorf("read personal roster: %w", err)
	}
	var personalErr error
	for _, r := range personal {
		if r.NodeID != node {
			continue
		}
		if err := lockMemberDelivery(ctx, conn, r.UserID, node); err != nil {
			personalErr = err
			continue
		}
		if _, err := reconcilePersonalSlot(ctx, conn, transport, r, true); err != nil {
			personalErr = err
		}
	}
	return personal, personalErr
}

func deliverInboundRoster(ctx context.Context, conn *pgxpool.Conn, transport *fleet.UserTransport, node uuid.UUID, revision int64, receipt *fleet.InboundReceipt) error {
	roster, err := readInboundRoster(ctx, conn, node, revision)
	if err != nil {
		return err
	}
	if receipt == nil {
		if refreshed, err := prepareInboundPeers(ctx, conn, node, revision, roster); err != nil {
			return err
		} else if refreshed != nil {
			roster = refreshed
		}
	}
	// The exclusive lock protects this partition through the final
	// refused-row retry. A failed list read cannot identify safe rows.
	personal, personalErr := recoverPersonalRosterLocked(ctx, conn, node, transport)
	if personalErr != nil && personal == nil {
		return personalErr
	}
	roster = ordinaryRoster(roster, personal, node)
	const batchSize = 250
	for start := 0; start < len(roster); start += batchSize {
		batch := inboundRosterBatch(roster[start:min(start+batchSize, len(roster))], receipt)
		if err := transport.AddInboundRoster(ctx, node, batch, receipt); err != nil {
			var refused *fleet.MembershipRevisionRequired
			if receipt != nil || !errors.As(err, &refused) {
				return fmt.Errorf("deliver inbound roster batch: %w", err)
			}
			if err := reconcileRefusedRoster(ctx, conn, transport, node, revision, refused.UserIDs); err != nil {
				return err
			}
		}
	}
	for _, item := range roster {
		if item.PendingAWG && receipt == nil {
			return errors.New("inbound roster has pending WireGuard addresses")
		}
	}
	return personalErr
}

// The caller owns the exclusive inbound delivery lock. Use its session and
// nonblocking member locks in normal delivery order. Waiting for NodeChange
// here would deadlock. A first push also cannot use DesiredNodeMembership,
// which deliberately waits for the first acknowledged configuration.
func reconcileRefusedRoster(ctx context.Context, conn *pgxpool.Conn, transport *fleet.UserTransport, node uuid.UUID, revision int64, users []uuid.UUID) error {
	for _, user := range users {
		if err := lockMemberDelivery(ctx, conn, user, node); err != nil {
			return err
		}
	}
	fresh, err := readInboundRoster(ctx, conn, node, revision)
	if err != nil {
		return err
	}
	return reconcileRosterRows(users, fresh, func(user uuid.UUID, add *wire.AddUserRequest) error {
		// The per-user fence is independent from the inbound configuration
		// revision. Both add and removal require the exact new revision ACK.
		fence, err := sqlcgen.New(conn).NextMembershipRevision(ctx)
		if err != nil {
			return fmt.Errorf("allocate roster reconciliation revision: %w", err)
		}
		if add == nil {
			err = transport.RemoveUser(ctx, node, user.String(), fence)
		} else {
			err = transport.AddUser(ctx, node, *add, fence)
		}
		if err != nil {
			return fmt.Errorf("confirm roster reconciliation: %w", err)
		}
		return nil
	})
}

func prepareInboundPeers(ctx context.Context, conn *pgxpool.Conn, node uuid.UUID, revision int64, roster []subscribers.InboundRosterEntry) ([]subscribers.InboundRosterEntry, error) {
	refetch := false
	for _, item := range roster {
		for _, peer := range item.Peers {
			user, err := uuid.Parse(item.Request.UserID)
			if err != nil {
				return nil, errors.New("invalid roster user identifier")
			}
			if err := reserveInboundPeer(ctx, conn, user, node, peer); err != nil && !errors.Is(err, errPeerGrantChanged) {
				return nil, err
			}
			refetch = true
		}
	}
	if !refetch {
		return nil, nil
	}
	return readInboundRoster(ctx, conn, node, revision)
}

func reserveInboundPeer(ctx context.Context, conn *pgxpool.Conn, user, node uuid.UUID, peer subscribers.AWGPeerRequest) error {
	err := pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if err := sqlcgen.New(tx).LimitPeerPreparationWait(ctx); err != nil {
			return fmt.Errorf("bound inbound peer reservation: %w", err)
		}
		reserved, err := subscribers.AllocateAWGPeers(ctx, tx, user, []subscribers.AWGPeerRequest{peer})
		if err != nil {
			return fmt.Errorf("reserve inbound peer: %w", err)
		}
		if reserved[peer.ProfileID].State != subscribers.AWGPeerReady {
			return nil
		}
		allowed, err := subscribers.CanCommitAWGPeer(ctx, tx, user, node, peer.ProfileID)
		if err != nil {
			return fmt.Errorf("authorize inbound peer reservation: %w", err)
		}
		if !allowed {
			return errPeerGrantChanged
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("commit inbound peer reservation: %w", err)
	}
	return nil
}

// resolveGeoManifest reads selected versions and files from one transaction.
// refs maps set name to the chain tags required by the node. An empty map is
// the explicit no-geo case and returns nil without touching SQL.
func resolveGeoManifest(ctx context.Context, tx pgx.Tx, node uuid.UUID, refs map[string][]string) (*routing.GeoManifest, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	if tx == nil || node == uuid.Nil {
		return nil, fmt.Errorf("resolve geo manifest: invalid snapshot")
	}
	sets := routing.NewGeoSets(nil).WithDB(tx)
	pins := provision.NewPins(tx)
	return resolveGeoManifestReaders(ctx, sets, pins, node, refs)
}

// WithPersonalDelivery serializes a source change with full roster pushes,
// ordinary membership delivery and entry ownership changes. No transaction
// needs to stay open during the mTLS exchange. The connection is borrowed
// only for the lifetime of fn.
func WithPersonalDelivery(ctx context.Context, pool *pgxpool.Pool, userID, nodeID uuid.UUID, fn func(*pgxpool.Conn) error) error {
	if pool == nil || userID == uuid.Nil || nodeID == uuid.Nil || fn == nil {
		return errors.New("invalid personal delivery scope")
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire personal delivery connection: %w", err)
	}
	defer releaseLocks(conn)
	if err := lockInboundDelivery(ctx, conn, nodeID, false); err != nil {
		return err
	}
	if err := lockMemberDelivery(ctx, conn, userID, nodeID); err != nil {
		return err
	}
	if err := lockEntryDelivery(ctx, conn, nodeID); err != nil {
		return err
	}
	return fn(conn)
}

// NextPersonalRevision uses the same monotonic sequence as /reconcileUser.
// A withdrawal must fence any request still in flight on the source endpoint.
func NextPersonalRevision(ctx context.Context, conn *pgxpool.Conn) (int64, error) {
	revision, err := sqlcgen.New(conn).NextMembershipRevision(ctx)
	if err != nil {
		return 0, fmt.Errorf("next personal source revision: %w", err)
	}
	return revision, nil
}

// A membership edit can introduce an existing squad denial. Persist
// that loss in the same transaction even if the user leaves the squad
// again before either River job runs.
func invalidateDeniedAWGGrants(ctx context.Context, tx pgx.Tx, user uuid.UUID) error {
	grants, err := exitrights.ActiveAWGPeerGrants(ctx, tx, user)
	if err != nil {
		return fmt.Errorf("list AWG grants for membership edit: %w", err)
	}
	if len(grants) == 0 {
		return nil
	}
	locked, err := productaccess.TryLock(ctx, tx)
	if err != nil {
		return fmt.Errorf("serialize AWG product decisions: %w", err)
	}
	if !locked {
		return productaccess.ErrConflict
	}
	now := time.Now().UTC()
	for _, grant := range grants {
		denied, err := productaccess.AWGProductDenied(ctx, tx, grant.ProductID, user, now)
		if err != nil {
			return fmt.Errorf("check AWG grant after membership edit: %w", err)
		}
		if !denied {
			err := subscribers.CheckAWGEntryEntitlement(ctx, tx, user, grant.ProfileID, grant.BindingID, grant.EntryNodeID)
			if err == nil {
				continue
			}
			if !errors.Is(err, subscribers.ErrAWGDeviceAccessDenied) {
				return fmt.Errorf("check AWG entry after membership edit: %w", err)
			}
		}
		grant.Revoked = true
		if err := exitrights.SaveAWGPeerGrant(ctx, tx, grant, grant.Version); err != nil {
			return fmt.Errorf("invalidate AWG membership grant: %w", err)
		}
	}
	return nil
}
