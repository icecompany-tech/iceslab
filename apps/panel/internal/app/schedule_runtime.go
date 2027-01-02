package app

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/certrotation"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/coreinstall"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/corereleases"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodematerial"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract/statspoll"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/geosets"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

type standScheduleRuntime struct {
	pool      *pgxpool.Pool
	writers   *operatorWriters
	nodes     *fleet.Nodes
	meter     *statspoll.Writer
	redis     *redis.Client
	logger    *slog.Logger
	mu        sync.Mutex
	state     map[uuid.UUID]*statspoll.State
	statsGate chan struct{}
	coreInst  *coreinstall.Store
	now       func() time.Time
}

func reconcileCoreInstall(op coreinstall.Operation, node coreinstall.Node, obs coreinstall.Observation, dispatchErr error, now time.Time) *coreinstall.Patch {
	if dispatchErr != nil {
		return coreinstall.DispatchFailure(op, dispatchErr, now)
	}
	return coreinstall.Reconcile(op, node, obs, true, now)
}

// RunStandScheduler serves only the explicit scheduler role on the stand.
func RunStandScheduler(ctx context.Context, pool *pgxpool.Pool, notify settings.Notifications, logger *slog.Logger, redisURL string) error {
	writers, err := newUserManagementWriter(pool, notify, logger)
	if err != nil {
		return fmt.Errorf("initialize scheduler effects: %w", err)
	}
	options, err := redis.ParseURL(redisURL)
	if err != nil {
		return errors.New("invalid scheduler Redis URL")
	}
	cache := redis.NewClient(options)
	defer func() { _ = cache.Close() }()
	r := &standScheduleRuntime{pool: pool, writers: writers, nodes: fleet.NewNodes(pool), meter: statspoll.NewWriter(pool), redis: cache, logger: logger, state: make(map[uuid.UUID]*statspoll.State), statsGate: make(chan struct{}, 1), coreInst: coreinstall.NewStore(pool)}
	if err := RunScheduledWorker(ctx, pool, logger, r); err != nil {
		return fmt.Errorf("stand scheduler: %w", err)
	}
	return nil
}

// A failing node does not prevent independent observations from being committed.
func runScheduledItems[T any](ctx context.Context, items []T, perform func(context.Context, T) error) error {
	var next, failed atomic.Int64
	var workers sync.WaitGroup
	for range min(8, len(items)) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for ctx.Err() == nil {
				i := int(next.Add(1) - 1)
				if i >= len(items) {
					return
				}
				if err := perform(ctx, items[i]); err != nil {
					failed.Add(1)
				}
			}
		}()
	}
	workers.Wait()
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("scheduler interrupted: %w", err)
	}
	if n := failed.Load(); n > 0 {
		return fmt.Errorf("%d scheduled items failed", n)
	}
	return nil
}

func (r *standScheduleRuntime) Run(ctx context.Context, name string, slot time.Time) error {
	switch name {
	case "reset-traffic-daily", "reset-traffic-monthly-rolling", "reset-traffic-weekly", "reset-traffic-monthly":
		strategy := map[string]string{"reset-traffic-daily": "day", "reset-traffic-monthly-rolling": "rolling", "reset-traffic-weekly": "week", "reset-traffic-monthly": "month"}[name]
		if _, err := r.writers.ResetTrafficForSchedule(ctx, strategy, slot); err != nil {
			return fmt.Errorf("scheduled traffic reset: %w", err)
		}
		return nil
	case "prune-node-minute-traffic", "prune-history":
		return r.runRetention(ctx, name, slot)
	case "review-find-expired", "review-find-exceeded-traffic":
		at := time.Now().UTC()
		list, err := r.writers.ListLimitCandidates(ctx, at)
		if err != nil {
			return fmt.Errorf("list limit candidates: %w", err)
		}
		reason := users.LimitExpired
		if name == "review-find-exceeded-traffic" {
			reason = users.LimitTraffic
		}
		return runScheduledItems(ctx, list, func(ctx context.Context, c users.LimitCandidate) error {
			if c.Reason != reason {
				return nil
			}
			_, err := r.writers.ApplyLimitCandidate(ctx, c, at)
			if err != nil {
				return fmt.Errorf("apply subscriber limit: %w", err)
			}
			return nil
		})
	case "node-metrics-poll":
		return r.enqueueMetrics(ctx)
	case "torrent-observations":
		return r.pollTorrentObservations(ctx)
	case "geo-url-refresh":
		if _, err := geosets.EnqueueDue(ctx, r.pool, slot); err != nil {
			return fmt.Errorf("enqueue due geo sources: %w", err)
		}
		return nil
	case "reconcile-orphan-users":
		if _, err := r.writers.ReconcileOrphanUsers(ctx, slot); err != nil {
			return fmt.Errorf("reconcile orphan users: %w", err)
		}
		return nil
	case "near-limits-digest":
		expiring, nearCap, err := r.writers.ListNearLimits(ctx, slot.UTC())
		if err != nil {
			return fmt.Errorf("list near limits: %w", err)
		}
		if err := r.writers.notifications.EnqueueNearLimitsDigest(ctx, users.FormatNearLimitsDigest(expiring, nearCap), slot); err != nil {
			return fmt.Errorf("enqueue near-limits digest: %w", err)
		}
		return nil
	case "core-release-import":
		if err := corereleases.New(r.pool).ScanHysteria(ctx, false); err != nil {
			return fmt.Errorf("scan hysteria releases: %w", err)
		}
		return nil
	case "xray-release-import":
		if err := corereleases.New(r.pool).ScanDueManaged(ctx); err != nil {
			return fmt.Errorf("scan managed releases: %w", err)
		}
		return nil
	case "node-drawing-check":
		return r.checkNodeDrawings(ctx)
	case "node-cert-renew":
		return r.renewNodeCertificates(ctx, slot)
	case "reconcile-core-installations":
		return r.reconcileCoreInstallations(ctx)
	case "node-healthcheck-poll":
		ids, err := r.nodes.PollNodeIDs(ctx)
		if err != nil {
			return fmt.Errorf("list active node IDs: %w", err)
		}
		return enqueueScheduledNodeHealth(ctx, ids)
	case "node-stats-poll":
		select {
		case r.statsGate <- struct{}{}:
			defer func() { <-r.statsGate }()
		case <-ctx.Done():
			return fmt.Errorf("wait for statistics poll: %w", ctx.Err())
		}
		list, err := r.nodes.PollNodes(ctx)
		if err != nil {
			return fmt.Errorf("list scheduled nodes: %w", err)
		}
		live := make(map[uuid.UUID]bool, len(list))
		for _, n := range list {
			live[n.ID] = true
		}
		r.mu.Lock()
		for id := range r.state {
			if !live[id] {
				delete(r.state, id)
			}
		}
		r.mu.Unlock()
		return runScheduledItems(ctx, list, func(ctx context.Context, n fleet.PollNode) error {
			if n.Status == "unreachable" {
				r.breakMinute(n.ID)
				return nil
			}
			return r.pollStats(ctx, n, slot)
		})
	default:
		return errors.New("unknown scheduled operation")
	}
}

// coreInstallOperation binds both acknowledgement paths to the versions in
// the persisted ticket. An incomplete ticket may report progress but cannot
// prove a successful installation.
func coreInstallOperation(op coreinstall.Operation, ticket string) coreinstall.Operation {
	op.ExpectedVersion, op.ExpectedToolsVersion = coreInstallExpectedVersions(op.Engine, ticket)
	return op
}

func coreInstallExpectedVersions(engine, ticket string) (string, string) {
	raw, err := base64.RawURLEncoding.DecodeString(ticket)
	if err != nil {
		return "", ""
	}
	var saved struct {
		Engine       string
		CoreVersions map[string]struct{ Version string }
		Recipe       json.RawMessage
	}
	if json.Unmarshal(raw, &saved) != nil || saved.Engine != engine {
		return "", ""
	}
	switch engine {
	case "naive", "amneziawg", "tproxy-server":
		if len(saved.CoreVersions) != 0 {
			return "", ""
		}
		if _, err := corereleases.ResolveRecipeInstall(engine, saved.Recipe); err != nil {
			return "", ""
		}
		var recipe struct{ Caddy, ModuleTag, ToolsTag, Commit string }
		if json.Unmarshal(saved.Recipe, &recipe) != nil {
			return "", ""
		}
		switch engine {
		case "naive":
			return strings.TrimPrefix(recipe.Caddy, "v"), ""
		case "amneziawg":
			if len(recipe.ModuleTag) > 64 || len(recipe.ToolsTag) > 64 ||
				strings.HasPrefix(recipe.ModuleTag, "v3.1.") != strings.HasPrefix(recipe.ToolsTag, "v3.1.") {
				return "", ""
			}
			return strings.TrimPrefix(recipe.ModuleTag, "v"), strings.TrimPrefix(recipe.ToolsTag, "v")
		default:
			return recipe.Commit, ""
		}
	case "xray", "singbox", "hysteria", "mieru", "mtproto":
		if len(saved.Recipe) != 0 || len(saved.CoreVersions) != 1 {
			return "", ""
		}
		component := engine
		switch engine {
		case "mieru":
			component = "mita"
		case "mtproto":
			component = "mtg"
		}
		release, ok := saved.CoreVersions[component]
		if !ok {
			// Existing panel tickets used the engine name as the key.
			release = saved.CoreVersions[engine]
		}
		return strings.TrimLeft(release.Version, "v"), ""
	default:
		return "", ""
	}
}

func (r *standScheduleRuntime) reconcileCoreInstallations(ctx context.Context) error {
	if r.coreInst == nil {
		return errors.New("core installation store unavailable")
	}
	rows, err := r.coreInst.ListActive(ctx, 32)
	if err != nil {
		return fmt.Errorf("list active core installations: %w", err)
	}
	transport := fleet.NewUserTransport(r.nodes)
	return runScheduledItems(ctx, rows, func(ctx context.Context, row coreinstall.Record) error {
		jobID, err := uuid.Parse(row.ID)
		if err != nil {
			return fmt.Errorf("invalid core installation id: %w", err)
		}
		op := coreInstallOperation(row.Operation, row.Ticket)
		now := time.Now().UTC()
		if r.now != nil {
			now = r.now().UTC()
		}
		obs, callErr := transport.CoreInstallation(ctx, row.NodeID, jobID)
		var patch *coreinstall.Patch
		var dispatchAck *fleet.CoreInstallation
		if callErr != nil && row.Status == coreinstall.Queued && !row.Accepted && row.NodeStatus != "disabled" && errors.Is(callErr, fleet.ErrCoreInstallationNotFound) && (row.ExpiresAt.IsZero() || now.Before(row.ExpiresAt)) {
			ack, dispatchErr := coreinstall.DispatchBinary(ctx, r.pool, transport, coreinstall.BinaryCreateResult{ID: jobID, NodeID: row.NodeID, Ticket: row.Ticket})
			if dispatchErr == nil {
				// DispatchBinary validates the acknowledgement envelope. Persist
				// only that actual ACK with the same status/accepted CAS fence.
				dispatchAck = &ack
			} else {
				callErr = nil
				patch = reconcileCoreInstall(op, coreinstall.Node{Disabled: row.NodeStatus == "disabled"}, coreinstall.Observation{}, dispatchErr, now)
			}
		}
		if patch == nil {
			observation := coreinstall.Observation{}
			if dispatchAck != nil {
				observation = coreinstall.Observation{ID: dispatchAck.ID, Engine: dispatchAck.Engine, Status: dispatchAck.Status, Version: dispatchAck.Version, ToolsVersion: dispatchAck.ToolsVersion, Code: dispatchAck.Code}
			} else if errors.Is(callErr, fleet.ErrCoreInstallationNotFound) {
				observation = coreinstall.Observation{Missing: true, MissingCode: "INSTALL_NOT_FOUND"}
			} else if callErr != nil {
				observation.MissingCode = "transport"
			} else {
				observation = coreinstall.Observation{ID: obs.ID, Engine: obs.Engine, Status: obs.Status, Version: obs.Version, ToolsVersion: obs.ToolsVersion, Code: obs.Code}
			}
			patch = reconcileCoreInstall(op, coreinstall.Node{Disabled: row.NodeStatus == "disabled"}, observation, nil, now)
		}
		_, err = r.coreInst.Apply(ctx, jobID, row.Status, row.Accepted, patch)
		if err != nil {
			return fmt.Errorf("apply core installation reconciliation: %w", err)
		}
		return nil
	})
}

// checkNodeDrawings repairs a missed inbound-sync enqueue without creating a
// new revision. The desired revision is authoritative; the queue operation is
// committed separately per node so one broken node cannot hide other repairs.
func (r *standScheduleRuntime) checkNodeDrawings(ctx context.Context) error {
	items, err := r.nodes.PollNodes(ctx)
	if err != nil {
		return fmt.Errorf("list nodes with stale drawings: %w", err)
	}
	return runScheduledItems(ctx, items, func(ctx context.Context, n fleet.PollNode) error {
		if n.DesiredRevision <= n.AppliedRevision || r.writers == nil || r.writers.nodes == nil {
			return nil
		}
		if err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			if err := r.writers.nodes.EnqueueExistingInboundSync(ctx, tx, n.ID, n.DesiredRevision); err != nil {
				return fmt.Errorf("queue stale drawing for %s: %w", n.ID, err)
			}
			return nil
		}); err != nil {
			return fmt.Errorf("repair stale node drawing: %w", err)
		}
		return nil
	})
}

const certRenewAhead = 30 * 24 * time.Hour

type rotationStore struct{ nodes *fleet.Nodes }

func (s rotationStore) Node(ctx context.Context, id uuid.UUID) (certrotation.Node, error) {
	n, ok, err := s.nodes.Live(ctx, id)
	if err != nil {
		return certrotation.Node{}, fmt.Errorf("read node for certificate rotation: %w", err)
	}
	if !ok {
		return certrotation.Node{}, certrotation.ErrNotFound
	}
	return certrotation.Node{ID: n.ID, Name: n.Name, Address: n.Address}, nil
}
func (s rotationStore) SaveCertificate(ctx context.Context, id uuid.UUID, at time.Time) error {
	if err := s.nodes.SaveCertificate(ctx, id, at); err != nil {
		return fmt.Errorf("save rotated node certificate: %w", err)
	}
	return nil
}

type rotationIssuer struct{ pool *pgxpool.Pool }

func (i rotationIssuer) Issue(ctx context.Context, n certrotation.Node, sans []string) (certrotation.Pair, error) {
	tx, err := i.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return certrotation.Pair{}, fmt.Errorf("begin certificate rotation transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	pair, err := nodematerial.IssueRotationCertificate(ctx, tx, n.Name, n.Address, sans)
	if err != nil {
		return certrotation.Pair{}, fmt.Errorf("issue rotation certificate: %w", err)
	}
	if err = tx.Commit(ctx); err != nil {
		return certrotation.Pair{}, fmt.Errorf("commit certificate rotation: %w", err)
	}
	return certrotation.Pair{CertPEM: pair.CertPEM, KeyPEM: pair.KeyPEM}, nil
}

type rotationAgent struct{ transport *fleet.UserTransport }

func (a rotationAgent) PresentedCertificate(ctx context.Context, id uuid.UUID) (*x509.Certificate, error) {
	cert, err := a.transport.PresentedCertificate(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("read presented certificate: %w", err)
	}
	return cert, nil
}
func (a rotationAgent) RotateCertificate(ctx context.Context, id uuid.UUID, cert, key string) (certrotation.RotateReply, error) {
	r, err := a.transport.RotateCertificate(ctx, id, cert, key)
	if err != nil {
		return certrotation.RotateReply{}, fmt.Errorf("rotate node certificate: %w", err)
	}
	at, err := time.Parse(time.RFC3339, r.ConfirmBy)
	if err != nil {
		return certrotation.RotateReply{}, fmt.Errorf("parse certificate confirmation deadline: %w", err)
	}
	return certrotation.RotateReply{Fingerprint: r.Fingerprint, ConfirmBy: at}, nil
}
func (a rotationAgent) ConfirmCertificate(ctx context.Context, id uuid.UUID, fp string) error {
	if err := a.transport.ConfirmCertificate(ctx, id, fp); err != nil {
		return fmt.Errorf("confirm rotated certificate: %w", err)
	}
	return nil
}

func (r *standScheduleRuntime) renewNodeCertificates(ctx context.Context, now time.Time) error {
	deadline := now.Add(certRenewAhead)
	for _, status := range []string{"online", "degraded"} {
		rows, _, err := r.nodes.Page(ctx, fleet.NodeFilter{Status: &status, Page: 1, Limit: 1000})
		if err != nil {
			return fmt.Errorf("list nodes for certificate renewal: %w", err)
		}
		for _, n := range rows {
			if n.CertFromHandshake || n.CertNotAfter == nil || n.CertNotAfter.After(deadline) {
				continue
			}
			tr := fleet.NewUserTransport(r.nodes)
			rot := certrotation.Rotator{Store: rotationStore{r.nodes}, Issuer: rotationIssuer{r.pool}, Agent: rotationAgent{tr}}
			if _, _, err := rot.Rotate(ctx, n.ID); err != nil {
				r.logger.Warn("node certificate renewal failed", "node", n.Name, "error", err)
			}
		}
	}
	return nil
}

// RunNodeHealth reads a new row version at execution, after any queue delay.
func (r *standScheduleRuntime) RunNodeHealth(ctx context.Context, id uuid.UUID) error {
	n, found, err := r.nodes.PollNode(ctx, id)
	if err != nil {
		return fmt.Errorf("read scheduled health target: %w", err)
	}
	if !found {
		return nil
	}
	return r.pollHealth(ctx, n)
}
