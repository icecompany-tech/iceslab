package queues

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/views/queues/sqlcgen"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"
)

const pageSize = 50

// River First accepts at most 10,000 rows including the requested page.
const maxOffset = 10_000 - pageSize

type queueSpec struct {
	public string
	rivers []string
}

func queueSpecs() []queueSpec {
	return []queueSpec{
		{public: "inbound-sync", rivers: []string{"inbound_sync"}},
		{public: "node-users", rivers: []string{"memberships"}},
		{public: "geo-sets", rivers: []string{"geo_sets"}},
		{public: "cron-tasks", rivers: []string{"scheduler", "scheduler_node_health", "scheduler_node_metrics"}},
	}
}

type Summary struct {
	Name         string `json:"name"`
	Paused       bool   `json:"paused"`
	Failed       int64  `json:"failed"`
	Waiting      int64  `json:"waiting"`
	Active       int64  `json:"active"`
	Delayed      int64  `json:"delayed"`
	Completed    int64  `json:"completed"`
	Completed24h *int64 `json:"completed24h"`
}

type Job struct {
	Ref         string  `json:"ref"`
	ID          string  `json:"id"`
	Operation   string  `json:"operation"`
	Attempts    int     `json:"attempts"`
	MaxAttempts int     `json:"maxAttempts"`
	CreatedAt   int64   `json:"createdAt"`
	StartedAt   *int64  `json:"startedAt"`
	FinishedAt  *int64  `json:"finishedAt"`
	Target      *string `json:"target"`
	Reason      *string `json:"reason"`
}

type Store struct{ pool *pgxpool.Pool }

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

func (s *Store) client() (*river.Client[pgx.Tx], error) {
	// The client is intentionally insert-only: queue administration must not
	// start workers in the HTTP process.
	return river.NewClient[pgx.Tx](riverpgxv5.New(s.pool), &river.Config{Schema: "panel"})
}

func (s *Store) Summary(ctx context.Context) ([]Summary, error) {
	return s.summaries(ctx, queueSpecs())
}

func (s *Store) summaries(ctx context.Context, specs []queueSpec) ([]Summary, error) {
	queries := sqlcgen.New(s.pool)
	result := make([]Summary, 0, len(specs))
	for _, spec := range specs {
		var out Summary
		out.Name = spec.public
		counts, err := queries.QueueSummary(ctx, spec.rivers)
		if err != nil {
			return nil, fmt.Errorf("read queue %s: %w", spec.public, err)
		}
		out.Failed, out.Waiting, out.Active = counts.FailedCount, counts.WaitingCount, counts.ActiveCount
		out.Delayed, out.Completed = counts.DelayedCount, counts.CompletedCount
		completed24h := counts.Completed24hCount
		out.Completed24h = &completed24h
		for _, riverQueue := range spec.rivers {
			pausedAt, err := queries.QueuePausedAt(ctx, riverQueue)
			if err == nil && pausedAt != nil {
				out.Paused = true
				break
			}
		}
		result = append(result, out)
	}
	return result, nil
}

// Keep notifications out of the registry and every mutation allowlist.
const notifications = "notifications"

func readSpec(name string) (queueSpec, bool) {
	if name == notifications {
		return queueSpec{public: name, rivers: []string{name}}, true
	}
	return findSpec(name)
}

func findSpec(name string) (queueSpec, bool) {
	for _, spec := range queueSpecs() {
		if spec.public == name {
			return spec, true
		}
	}
	return queueSpec{}, false
}

func statesFor(state string) ([]rivertype.JobState, bool) {
	switch state {
	case "failed":
		return []rivertype.JobState{rivertype.JobStateDiscarded, rivertype.JobStateCancelled}, true
	case "waiting":
		return []rivertype.JobState{rivertype.JobStateAvailable, rivertype.JobStatePending}, true
	case "active":
		return []rivertype.JobState{rivertype.JobStateRunning}, true
	case "delayed":
		return []rivertype.JobState{rivertype.JobStateScheduled}, true
	case "completed":
		return []rivertype.JobState{rivertype.JobStateCompleted}, true
	default:
		return nil, false
	}
}

func refFor(queue string, id int64) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s:%d", queue, id)))
	return hex.EncodeToString(h[:])
}

func operationAndTarget(queue string, row *rivertype.JobRow) (string, *string) {
	if queue == notifications {
		if row.Kind == "near_limits_digest" {
			return row.Kind, nil
		}
		return "job", nil
	}
	operation := "job"
	target := (*string)(nil)
	var args map[string]any
	_ = json.Unmarshal(row.EncodedArgs, &args)
	switch row.Kind {
	case "apply_node_inbounds", "backfill_node", "membership_node":
		operation = row.Kind
		if id, ok := args["nodeId"].(string); ok {
			target = stringPtr("node")
		} else {
			_ = id
		}
	case "membership_reconcile", "add_user", "remove_user":
		operation = row.Kind
		if _, ok := args["userId"].(string); ok {
			target = stringPtr("user")
		}
	case "fetch_geo_set":
		operation = row.Kind
		if _, ok := args["setId"].(string); ok {
			target = stringPtr("geo-set")
		}
	default:
		if strings.HasPrefix(row.Kind, "scheduled_") {
			operation = row.Kind
		}
	}
	return operation, target
}

func project(queue string, row *rivertype.JobRow) Job {
	operation, target := operationAndTarget(queue, row)
	var reason *string
	if n := len(row.Errors); n > 0 {
		value := "failed"
		text := row.Errors[n-1].Error
		switch {
		case queue == notifications && operation == "near_limits_digest" && strings.Contains(text, "daily digest delivery unconfirmed"):
			value = "delivery_unknown"
		case strings.Contains(strings.ToLower(text), "timeout"):
			value = "timeout"
		case strings.Contains(text, "refused"):
			value = "refused"
		case strings.Contains(strings.ToLower(text), "tls"):
			value = "tls"
		}
		reason = stringPtr(value)
	}
	return Job{Ref: refFor(queue, row.ID), ID: fmt.Sprint(row.ID), Operation: operation, Attempts: row.Attempt, MaxAttempts: row.MaxAttempts,
		CreatedAt: row.CreatedAt.UnixMilli(), StartedAt: millis(row.AttemptedAt), FinishedAt: millis(row.FinalizedAt), Target: target, Reason: reason}
}

func stringPtr(s string) *string { return &s }
func millis(t *time.Time) *int64 {
	if t == nil {
		return nil
	}
	v := t.UnixMilli()
	return &v
}

func (s *Store) Jobs(ctx context.Context, name, state string, offset int) ([]Job, Summary, error) {
	spec, ok := readSpec(name)
	if !ok {
		return nil, Summary{}, fmt.Errorf("queue not found")
	}
	states, ok := statesFor(state)
	if name == notifications && state == "delayed" {
		states = append(states, rivertype.JobStateRetryable)
	}
	if !ok || offset < 0 || offset > maxOffset {
		return nil, Summary{}, fmt.Errorf("invalid queue query")
	}
	client, err := s.client()
	if err != nil {
		return nil, Summary{}, err
	}
	result, err := client.JobList(ctx, river.NewJobListParams().Queues(spec.rivers...).States(states...).First(offset+pageSize))
	if err != nil {
		return nil, Summary{}, fmt.Errorf("list queue jobs: %w", err)
	}
	rows := make([]Job, 0, pageSize)
	for i, row := range result.Jobs {
		if i >= offset {
			rows = append(rows, project(name, row))
		}
	}
	summaries, err := s.summaries(ctx, []queueSpec{spec})
	if err != nil {
		return nil, Summary{}, err
	}
	return rows, summaries[0], nil
}

func (s *Store) Change(ctx context.Context, name, action string, refs []string, offset int) (int, int, error) {
	spec, ok := findSpec(name)
	if !ok {
		return 0, len(refs), fmt.Errorf("queue not found")
	}
	if offset < 0 || offset > maxOffset || len(refs) == 0 || len(refs) > pageSize {
		return 0, len(refs), fmt.Errorf("invalid queue selection")
	}
	if action != "retry" && action != "clear" {
		return 0, len(refs), fmt.Errorf("invalid queue action")
	}
	client, err := s.client()
	if err != nil {
		return 0, len(refs), err
	}
	result, err := client.JobList(ctx, river.NewJobListParams().Queues(spec.rivers...).States(rivertype.JobStateDiscarded, rivertype.JobStateCancelled).First(offset+pageSize))
	if err != nil {
		return 0, len(refs), err
	}
	wanted := make(map[string]struct{}, len(refs))
	for _, ref := range refs {
		wanted[ref] = struct{}{}
	}
	selected := make([]int64, 0, len(refs))
	for i, row := range result.Jobs {
		if i >= offset {
			if _, exists := wanted[refFor(name, row.ID)]; exists {
				selected = append(selected, row.ID)
			}
		}
	}
	if len(selected) != len(refs) {
		return 0, len(refs), fmt.Errorf("queue changed")
	}
	// Lock in a stable order and recheck after listing. Another operator
	// may already have retried a job, which must never be deleted as failed.
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		locked, lockErr := sqlcgen.New(tx).LockFailedJobs(ctx, sqlcgen.LockFailedJobsParams{Ids: selected, Queues: spec.rivers})
		if lockErr != nil {
			return fmt.Errorf("lock selected jobs: %w", lockErr)
		}
		if locked != int64(len(selected)) {
			return fmt.Errorf("queue changed")
		}
		for _, id := range selected {
			var changeErr error
			if action == "retry" {
				_, changeErr = client.JobRetryTx(ctx, tx, id)
			} else {
				_, changeErr = client.JobDeleteTx(ctx, tx, id)
			}
			if changeErr != nil {
				return fmt.Errorf("change selected job: %w", changeErr)
			}
		}
		return nil
	})
	if err != nil {
		return 0, len(refs), fmt.Errorf("change queue selection: %w", err)
	}
	return len(selected), len(refs), nil
}

func (s *Store) Pause(ctx context.Context, name string, paused bool) error {
	spec, ok := findSpec(name)
	if !ok {
		return fmt.Errorf("queue not found")
	}
	client, err := s.client()
	if err != nil {
		return fmt.Errorf("initialize queue client: %w", err)
	}
	for _, riverQueue := range spec.rivers {
		if paused {
			if err := client.QueuePause(ctx, riverQueue, nil); err != nil {
				return fmt.Errorf("pause queue %s: %w", riverQueue, err)
			}
		} else if err := client.QueueResume(ctx, riverQueue, nil); err != nil {
			return fmt.Errorf("resume queue %s: %w", riverQueue, err)
		}
	}
	return nil
}
