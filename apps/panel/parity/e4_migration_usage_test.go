package parity_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	metering "github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract"
	"github.com/jackc/pgx/v5"
)

func TestE4MigrationUsagePostgres(t *testing.T) {
	withProductAccessOperator(t, func(f productAccessOperator) {
		const gib = int64(1 << 30)
		f.login(t)

		userA, userB := uuid.Nil, uuid.Nil
		pollNode := uuid.New()
		sourceA := "t27-usage-source-a-" + uuid.NewString()
		sourceB := "t27-usage-source-b-" + uuid.NewString()
		f.cleanup(func() {
			ctx := context.Background()
			if _, err := f.pool.Exec(ctx, "DELETE FROM node_user_usage_history WHERE node_id=$1", pollNode); err != nil {
				t.Log("migration usage history cleanup failed")
			}
			if _, err := f.pool.Exec(ctx, "DELETE FROM node_user_traffic_snapshot WHERE node_id=$1", pollNode); err != nil {
				t.Log("migration usage snapshot cleanup failed")
			}
			if _, err := f.pool.Exec(ctx, "DELETE FROM user_traffic WHERE user_id = ANY($1::uuid[])", []uuid.UUID{userA, userB}); err != nil {
				t.Log("migration usage traffic cleanup failed")
			}
			if _, err := f.pool.Exec(ctx, "DELETE FROM users WHERE id = ANY($1::uuid[])", []uuid.UUID{userA, userB}); err != nil {
				t.Log("migration usage user cleanup failed")
			}
			if _, err := f.pool.Exec(ctx, "DELETE FROM nodes WHERE id=$1", pollNode); err != nil {
				t.Log("migration usage node cleanup failed")
			}
		})
		f.exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,last_inbound_sync_at,updated_at)
			VALUES($1,'t27-usage-node','127.0.0.2:2','online',decode('00','hex'),now(),now())`, pollNode)

		oldExpiry := time.Date(2030, 1, 15, 12, 0, 0, 123000000, time.UTC)
		payloadA := map[string]any{
			"username":             "t27-usage-a-" + uuid.NewString(),
			"sourceId":             sourceA,
			"subscriptionToken":    "t27-usage-token-a-" + uuid.NewString(),
			"vlessUuid":            uuid.NewString(),
			"expireAt":             oldExpiry.Format(time.RFC3339Nano),
			"trafficLimitGb":       3,
			"trafficLimitStrategy": "no_reset",
			"enabledProtocols":     []string{"xray"},
		}
		status, body := f.request(t, true, http.MethodPost, "/api/users", payloadA, f.origin)
		if status != http.StatusCreated {
			t.Fatalf("create usage user A: HTTP %d (%s)", status, responseError(body))
		}
		userA = t27FindUser(t, f, payloadA["username"].(string))
		status, body = f.request(t, true, http.MethodPut, "/api/users/"+userA.String(), map[string]any{"status": "disabled"}, f.origin)
		if status != http.StatusOK || mapString(body, "status") != "disabled" {
			t.Fatalf("disable usage user A: HTTP %d (%s)", status, responseError(body))
		}
		t273AssertUserGate(t, f, userA, "disabled", sourceA, ptrInt64(3*gib), "no_reset")
		t273AssertUserAPI(t, f, userA, "disabled", 0, 0, nil, ptrInt64(3*gib))

		payloadB := map[string]any{
			"username":          "t27-usage-b-" + uuid.NewString(),
			"sourceId":          sourceB,
			"subscriptionToken": "t27-usage-token-b-" + uuid.NewString(),
			"vlessUuid":         uuid.NewString(),
			"expireAt":          oldExpiry.Format(time.RFC3339Nano),
			"enabledProtocols":  []string{"xray"},
		}
		status, body = f.request(t, true, http.MethodPost, "/api/users", payloadB, f.origin)
		if status != http.StatusCreated {
			t.Fatalf("create usage user B: HTTP %d (%s)", status, responseError(body))
		}
		userB = t27FindUser(t, f, payloadB["username"].(string))
		t273AssertUserGate(t, f, userB, "active", sourceB, nil, "no_reset")
		t273AssertUserAPI(t, f, userB, "active", 0, 0, nil, nil)
		status, body = f.request(t, true, http.MethodPut, "/api/users/"+userB.String(), map[string]any{"status": "disabled"}, f.origin)
		if status != http.StatusOK || mapString(body, "status") != "disabled" {
			t.Fatalf("disable unlimited usage user B: HTTP %d (%s)", status, responseError(body))
		}
		t273AssertUserGate(t, f, userB, "disabled", sourceB, nil, "no_reset")
		t273AssertUserAPI(t, f, userB, "disabled", 0, 0, nil, nil)
		f.exec("DELETE FROM user_traffic WHERE user_id=$1", userB)
		bigUsage := metering.UsageTransfer{
			UserID: userB, SourceID: sourceB, Strategy: "no_reset", Before: metering.MigrationUsage{},
			After: metering.MigrationUsage{UsedBytes: 9007199254740993, LifetimeBytes: 9007199254741993},
		}
		bigTx, bigErr := f.pool.BeginTx(f.ctx, pgx.TxOptions{})
		if bigErr != nil {
			t.Fatal("begin bigint usage rollback")
		}
		changed, bigErr := metering.ImportUsage(f.ctx, bigTx, bigUsage)
		if bigErr != nil || !changed {
			_ = bigTx.Rollback(context.Background())
			t.Fatalf("bigint usage import before rollback: changed=%t err=%s", changed, t273ErrorState(bigErr))
		}
		bigState := t273ReadUsage(t, bigTx, userB)
		if !bigState.present || !bigState.matches(bigUsage.After) {
			_ = bigTx.Rollback(context.Background())
			t.Fatal("bigint usage import lost exact counters inside its transaction")
		}
		if err := bigTx.Rollback(context.Background()); err != nil {
			t.Fatal("rollback bigint usage import")
		}
		t273AssertAbsentUsage(t, f, userB)

		resetAt := time.Date(2026, 11, 19, 4, 5, 6, 123000000, time.UTC)
		bUsage := metering.UsageTransfer{
			UserID: userB, SourceID: sourceB, LimitBytes: nil, Strategy: "no_reset",
			Before: metering.MigrationUsage{},
			After:  metering.MigrationUsage{UsedBytes: 2222, LifetimeBytes: 3333, LastResetAt: &resetAt},
		}
		t273CommitImport(t, f, bUsage)
		t273AssertUsage(t, f, userB, bUsage.After)
		t273AssertUserAPI(t, f, userB, "disabled", bUsage.After.UsedBytes, bUsage.After.LifetimeBytes, bUsage.After.LastResetAt, nil)
		status, body = f.request(t, true, http.MethodPut, "/api/users/"+userB.String(), map[string]any{"status": "active"}, f.origin)
		if status != http.StatusOK || mapString(body, "status") != "active" {
			t.Fatalf("enable unlimited usage user B: HTTP %d (%s)", status, responseError(body))
		}
		t273AssertUserAPI(t, f, userB, "active", bUsage.After.UsedBytes, bUsage.After.LifetimeBytes, bUsage.After.LastResetAt, nil)
		first := metering.UsageTransfer{
			UserID:     userA,
			SourceID:   sourceA,
			LimitBytes: ptrInt64(3 * gib),
			Strategy:   "no_reset",
			Before:     metering.MigrationUsage{},
			After: metering.MigrationUsage{
				UsedBytes: 1234567, LifetimeBytes: 9876543, LastResetAt: &resetAt,
			},
		}
		f.exec("DELETE FROM user_traffic WHERE user_id=$1", userA)
		t273AssertAbsentUsage(t, f, userA)

		tx, err := f.pool.BeginTx(f.ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatal("begin usage rollback transaction")
		}
		changed, err = metering.ImportUsage(f.ctx, tx, first)
		if err != nil || !changed {
			_ = tx.Rollback(context.Background())
			t.Fatalf("initial usage import before rollback: changed=%t err=%s", changed, t273ErrorState(err))
		}
		inside := t273ReadUsage(t, tx, userA)
		if !inside.present || !inside.matches(first.After) {
			_ = tx.Rollback(context.Background())
			t.Fatal("initial usage import was not visible inside its transaction")
		}
		if err := tx.Rollback(context.Background()); err != nil {
			t.Fatal("rollback initial usage import")
		}
		t273AssertAbsentUsage(t, f, userA)
		t273AssertUserAPI(t, f, userA, "disabled", 0, 0, nil, ptrInt64(3*gib))

		t273CommitImport(t, f, first)
		t273AssertUsage(t, f, userA, first.After)
		t273AssertUserAPI(t, f, userA, "disabled", first.After.UsedBytes, first.After.LifetimeBytes, first.After.LastResetAt, ptrInt64(3*gib))
		t273ReplayImport(t, f, first)

		second := first
		second.Before = first.After
		second.After = metering.MigrationUsage{
			UsedBytes:     first.After.UsedBytes + 700,
			LifetimeBytes: first.After.LifetimeBytes + 700,
			LastResetAt:   &resetAt,
		}
		t273CommitImport(t, f, second)
		t273AssertUsage(t, f, userA, second.After)
		t273AssertUserAPI(t, f, userA, "disabled", second.After.UsedBytes, second.After.LifetimeBytes, second.After.LastResetAt, ptrInt64(3*gib))

		baseline := second.After
		staleBefore := metering.MigrationUsage{UsedBytes: baseline.UsedBytes - 1, LifetimeBytes: baseline.LifetimeBytes - 1, LastResetAt: baseline.LastResetAt}
		staleAfter := migrationUsageAdd(baseline, 5)
		invalid := []metering.UsageTransfer{
			{UserID: userA, SourceID: sourceA, LimitBytes: ptrInt64(3 * gib), Strategy: "no_reset", Before: staleBefore, After: staleAfter},
			{UserID: userA, SourceID: sourceB, LimitBytes: ptrInt64(3 * gib), Strategy: "no_reset", Before: baseline, After: migrationUsageAdd(baseline, 1)},
			{UserID: userB, SourceID: sourceA, LimitBytes: ptrInt64(3 * gib), Strategy: "no_reset", Before: baseline, After: migrationUsageAdd(baseline, 1)},
			{UserID: userA, SourceID: sourceA, LimitBytes: nil, Strategy: "no_reset", Before: baseline, After: migrationUsageAdd(baseline, 1)},
			{UserID: userA, SourceID: sourceA, LimitBytes: ptrInt64(3 * gib), Strategy: "rolling", Before: baseline, After: migrationUsageAdd(baseline, 1)},
			{UserID: userA, SourceID: sourceA, LimitBytes: ptrInt64(3 * gib), Strategy: "no_reset", Before: baseline, After: metering.MigrationUsage{UsedBytes: baseline.UsedBytes + 1, LifetimeBytes: baseline.LifetimeBytes + 1, LastResetAt: ptrTime(resetAt.Add(time.Second))}},
			{UserID: userA, SourceID: sourceA, LimitBytes: ptrInt64(3 * gib), Strategy: "no_reset", Before: baseline, After: metering.MigrationUsage{UsedBytes: -1, LifetimeBytes: 0, LastResetAt: baseline.LastResetAt}},
			{UserID: userA, SourceID: sourceA, LimitBytes: ptrInt64(3 * gib), Strategy: "no_reset", Before: baseline, After: metering.MigrationUsage{UsedBytes: baseline.UsedBytes + 10, LifetimeBytes: baseline.UsedBytes + 1, LastResetAt: baseline.LastResetAt}},
			{UserID: userA, SourceID: sourceA, LimitBytes: ptrInt64(3 * gib), Strategy: "no_reset", Before: baseline, After: metering.MigrationUsage{UsedBytes: baseline.UsedBytes - 1, LifetimeBytes: baseline.LifetimeBytes, LastResetAt: baseline.LastResetAt}},
			{UserID: userA, SourceID: sourceA, LimitBytes: ptrInt64(3 * gib), Strategy: "no_reset", Before: baseline, After: metering.MigrationUsage{UsedBytes: 3*gib + 1, LifetimeBytes: 3*gib + 1, LastResetAt: baseline.LastResetAt}},
		}
		for _, in := range invalid {
			t273AssertConflictNoChange(t, f, in, userA, userB)
		}
		t273AssertUserAPI(t, f, userA, "disabled", baseline.UsedBytes, baseline.LifetimeBytes, baseline.LastResetAt, ptrInt64(3*gib))

		activeAttempt := metering.UsageTransfer{UserID: userA, SourceID: sourceA, LimitBytes: ptrInt64(3 * gib), Strategy: "no_reset", Before: baseline, After: migrationUsageAdd(baseline, 7)}
		status, body = f.request(t, true, http.MethodPut, "/api/users/"+userA.String(), map[string]any{"status": "active"}, f.origin)
		if status != http.StatusOK || mapString(body, "status") != "active" {
			t.Fatalf("enable imported usage user A: HTTP %d (%s)", status, responseError(body))
		}
		t273AssertConflictNoChange(t, f, activeAttempt, userA)
		t273AssertUserGate(t, f, userA, "active", sourceA, ptrInt64(3*gib), "no_reset")
		t273AssertUserAPI(t, f, userA, "active", baseline.UsedBytes, baseline.LifetimeBytes, baseline.LastResetAt, ptrInt64(3*gib))

		usageBeforeExpiry := t273ReadUsage(t, f.pool, userA)
		expiryAfter := time.Date(2030, 2, 15, 12, 0, 0, 456000000, time.UTC)
		status, body = f.request(t, true, http.MethodPut, "/api/users/"+userA.String(), map[string]any{"expireAt": expiryAfter.Format(time.RFC3339Nano)}, f.origin)
		if status != http.StatusOK || !t27ParseExpiry(t, mapString(body, "expireAt")).Equal(expiryAfter) {
			t.Fatalf("term-only usage user update: HTTP %d (%s)", status, responseError(body))
		}
		t273AssertUserExpiry(t, f, userA, expiryAfter)
		if usageAfterExpiry := t273ReadUsage(t, f.pool, userA); !t273SameUsageState(usageBeforeExpiry, usageAfterExpiry) {
			t.Fatal("term-only user update changed imported usage or its row identity")
		}
		t273AssertUserAPI(t, f, userA, "active", baseline.UsedBytes, baseline.LifetimeBytes, baseline.LastResetAt, ptrInt64(3*gib))

		status, body = f.request(t, true, http.MethodPut, "/api/users/"+userA.String(), map[string]any{"status": "disabled"}, f.origin)
		if status != http.StatusOK || mapString(body, "status") != "disabled" {
			t.Fatalf("disable usage user A for concurrent import: HTTP %d (%s)", status, responseError(body))
		}
		t273AssertPollConflict(t, f, userA, sourceA, ptrInt64(3*gib), baseline)
		t273AssertHistoryOnlyConflict(t, f, userA, sourceA, ptrInt64(3*gib), baseline, pollNode)
		t273AssertSnapshotOnlyConflict(t, f, userA, sourceA, ptrInt64(3*gib), baseline, pollNode)
		t273AssertZeroSnapshotAllowed(t, f, userA, sourceA, ptrInt64(3*gib), baseline, pollNode)
		t273AssertRepeatableReadRejected(t, f, userA, sourceA, ptrInt64(3*gib), baseline)
		t273AssertUserAPI(t, f, userA, "disabled", baseline.UsedBytes, baseline.LifetimeBytes, baseline.LastResetAt, ptrInt64(3*gib))
		left := metering.UsageTransfer{UserID: userA, SourceID: sourceA, LimitBytes: ptrInt64(3 * gib), Strategy: "no_reset", Before: baseline, After: migrationUsageAdd(baseline, 11)}
		right := metering.UsageTransfer{UserID: userA, SourceID: sourceA, LimitBytes: ptrInt64(3 * gib), Strategy: "no_reset", Before: baseline, After: migrationUsageAdd(baseline, 22)}
		t273AssertConcurrentImports(t, f, left, right, userA)
		t273AssertPollWait(t, f, userA, sourceA, ptrInt64(3*gib), t273ReadUsage(t, f.pool, userA).usage)
	})
}

type t273UsageState struct {
	present bool
	xmin    string
	usage   metering.MigrationUsage
	online  *time.Time
}

type t273Queryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func t273ReadUsage(t *testing.T, q t273Queryer, user uuid.UUID) t273UsageState {
	t.Helper()
	var state t273UsageState
	var used, lifetime int64
	var reset *time.Time
	var online *time.Time
	var xmin string
	err := q.QueryRow(context.Background(), `SELECT xmin::text,used_traffic_bytes,lifetime_traffic_bytes,last_traffic_reset_at,online_at
		FROM user_traffic WHERE user_id=$1`, user).Scan(&xmin, &used, &lifetime, &reset, &online)
	if errors.Is(err, pgx.ErrNoRows) {
		return state
	}
	if err != nil {
		t.Fatal("read migrated usage state")
	}
	state.present = true
	state.xmin = xmin
	state.usage = metering.MigrationUsage{UsedBytes: used, LifetimeBytes: lifetime, LastResetAt: reset}
	state.online = online
	return state
}

func (s t273UsageState) matches(want metering.MigrationUsage) bool {
	return s.present && t273SameUsage(s.usage, want)
}

func t273SameUsageState(a, b t273UsageState) bool {
	return a.present == b.present && a.xmin == b.xmin && sameOptionalTime(a.online, b.online) && (!a.present || t273SameUsage(a.usage, b.usage))
}

func t273SameUsage(a, b metering.MigrationUsage) bool {
	return a.UsedBytes == b.UsedBytes && a.LifetimeBytes == b.LifetimeBytes && sameOptionalTime(a.LastResetAt, b.LastResetAt)
}

func t273AssertAbsentUsage(t *testing.T, f productAccessOperator, user uuid.UUID) {
	if got := t273ReadUsage(t, f.pool, user); got.present {
		t.Fatal("usage row survived the rolled-back migration import")
	}
}

func t273AssertUsage(t *testing.T, f productAccessOperator, user uuid.UUID, want metering.MigrationUsage) {
	if got := t273ReadUsage(t, f.pool, user); !got.matches(want) {
		t.Fatal("database usage does not match the migrated counters")
	}
}

func t273CommitImport(t *testing.T, f productAccessOperator, in metering.UsageTransfer) {
	tx, err := f.pool.BeginTx(f.ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal("begin usage import")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	changed, err := metering.ImportUsage(f.ctx, tx, in)
	if err != nil || !changed {
		t.Fatalf("usage import did not change state: changed=%t err=%s", changed, t273ErrorState(err))
	}
	if err := tx.Commit(f.ctx); err != nil {
		t.Fatal("commit usage import")
	}
}

func t273ReplayImport(t *testing.T, f productAccessOperator, in metering.UsageTransfer) {
	tx, err := f.pool.BeginTx(f.ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal("begin usage replay")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	before := t273ReadUsage(t, tx, in.UserID)
	changed, err := metering.ImportUsage(f.ctx, tx, in)
	if err != nil || changed {
		t.Fatalf("exact usage replay was not idempotent: changed=%t err=%s", changed, t273ErrorState(err))
	}
	after := t273ReadUsage(t, tx, in.UserID)
	if !t273SameUsageState(before, after) {
		t.Fatal("exact usage replay changed the usage row")
	}
	if err := tx.Commit(f.ctx); err != nil {
		t.Fatal("commit exact usage replay")
	}
}

func t273AssertConflictNoChange(t *testing.T, f productAccessOperator, in metering.UsageTransfer, ids ...uuid.UUID) {
	tx, err := f.pool.BeginTx(f.ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal("begin rejected usage import")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	before := make(map[uuid.UUID]t273UsageState, len(ids))
	for _, id := range ids {
		before[id] = t273ReadUsage(t, tx, id)
	}
	changed, err := metering.ImportUsage(f.ctx, tx, in)
	if changed || !errors.Is(err, metering.ErrUsageConflict) {
		t.Fatalf("invalid usage import was accepted or returned the wrong error: changed=%t err=%s", changed, t273ErrorState(err))
	}
	for _, id := range ids {
		if after := t273ReadUsage(t, tx, id); !t273SameUsageState(before[id], after) {
			t.Fatal("rejected usage import changed a usage row before rollback")
		}
	}
}

func t273AssertPollConflict(t *testing.T, f productAccessOperator, user uuid.UUID, source string, limit *int64, baseline metering.MigrationUsage) {
	tx, err := f.pool.BeginTx(f.ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal("begin synthetic poll conflict")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	before := t273ReadUsage(t, tx, user)
	if !before.matches(baseline) {
		t.Fatal("synthetic poll started from the wrong usage snapshot")
	}
	pollAfter := migrationUsageAdd(baseline, 13)
	pollAt := time.Date(2026, 12, 15, 9, 10, 11, 654000000, time.UTC)
	if _, err := tx.Exec(f.ctx, `UPDATE user_traffic
		SET used_traffic_bytes=$2,lifetime_traffic_bytes=$3,online_at=$4 WHERE user_id=$1`, user, pollAfter.UsedBytes, pollAfter.LifetimeBytes, pollAt); err != nil {
		t.Fatal("seed synthetic local poll")
	}
	pollState := t273ReadUsage(t, tx, user)
	if !pollState.matches(pollAfter) || pollState.online == nil || !pollState.online.Equal(pollAt) {
		t.Fatal("synthetic local poll did not establish its exact state")
	}
	changed, err := metering.ImportUsage(f.ctx, tx, metering.UsageTransfer{
		UserID: user, SourceID: source, LimitBytes: limit, Strategy: "no_reset", Before: baseline, After: pollAfter,
	})
	if changed || !errors.Is(err, metering.ErrUsageConflict) {
		t.Fatalf("local poll collision was accepted: changed=%t err=%s", changed, t273ErrorState(err))
	}
	if observed := t273ReadUsage(t, tx, user); !t273SameUsageState(pollState, observed) {
		t.Fatal("local poll metadata or counters changed before rollback")
	}
	if err := tx.Rollback(context.Background()); err != nil {
		t.Fatal("rollback synthetic poll conflict")
	}
	t273AssertUsage(t, f, user, baseline)
}

func t273AssertHistoryOnlyConflict(t *testing.T, f productAccessOperator, user uuid.UUID, source string, limit *int64, baseline metering.MigrationUsage, node uuid.UUID) {
	tx, err := f.pool.BeginTx(f.ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal("begin history-only conflict")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	before := t273ReadUsage(t, tx, user)
	after := migrationUsageAdd(baseline, 17)
	if _, err := tx.Exec(f.ctx, `INSERT INTO node_user_usage_history(node_id,user_id,date,bytes_in,bytes_out)
		VALUES($1,$2,$3,8,9)`, node, user, time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal("seed history-only local poll")
	}
	changed, err := metering.ImportUsage(f.ctx, tx, metering.UsageTransfer{
		UserID: user, SourceID: source, LimitBytes: limit, Strategy: "no_reset", Before: baseline, After: after,
	})
	if changed || !errors.Is(err, metering.ErrUsageConflict) {
		t.Fatalf("history-only local poll was accepted: changed=%t err=%s", changed, t273ErrorState(err))
	}
	if observed := t273ReadUsage(t, tx, user); !t273SameUsageState(before, observed) {
		t.Fatal("history-only conflict changed current usage")
	}
	var history int
	if err := tx.QueryRow(f.ctx, "SELECT count(*) FROM node_user_usage_history WHERE node_id=$1 AND user_id=$2", node, user).Scan(&history); err != nil || history != 1 {
		t.Fatal("history-only local poll was not retained until rollback")
	}
	if err := tx.Rollback(context.Background()); err != nil {
		t.Fatal("rollback history-only conflict")
	}
	t273AssertUsage(t, f, user, baseline)
}

func t273AssertSnapshotOnlyConflict(t *testing.T, f productAccessOperator, user uuid.UUID, source string, limit *int64, baseline metering.MigrationUsage, node uuid.UUID) {
	tx, err := f.pool.BeginTx(f.ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal("begin snapshot-only conflict")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	before := t273ReadUsage(t, tx, user)
	after := migrationUsageAdd(baseline, 17)
	if _, err := tx.Exec(f.ctx, `INSERT INTO node_user_traffic_snapshot(node_id,user_id,protocol,engine,cum_in,cum_out,updated_at)
		VALUES($1,$2,'xray','xray',8,9,$3)`, node, user, time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal("seed positive snapshot-only local poll")
	}
	changed, err := metering.ImportUsage(f.ctx, tx, metering.UsageTransfer{
		UserID: user, SourceID: source, LimitBytes: limit, Strategy: "no_reset", Before: baseline, After: after,
	})
	if changed || !errors.Is(err, metering.ErrUsageConflict) {
		t.Fatalf("positive snapshot-only local poll was accepted: changed=%t err=%s", changed, t273ErrorState(err))
	}
	if observed := t273ReadUsage(t, tx, user); !t273SameUsageState(before, observed) {
		t.Fatal("snapshot-only conflict changed current usage")
	}
	if err := tx.Rollback(context.Background()); err != nil {
		t.Fatal("rollback snapshot-only conflict")
	}
	t273AssertUsage(t, f, user, baseline)
}

func t273AssertZeroSnapshotAllowed(t *testing.T, f productAccessOperator, user uuid.UUID, source string, limit *int64, baseline metering.MigrationUsage, node uuid.UUID) {
	tx, err := f.pool.BeginTx(f.ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal("begin zero snapshot import")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	after := migrationUsageAdd(baseline, 19)
	if _, err := tx.Exec(f.ctx, `INSERT INTO node_user_traffic_snapshot(node_id,user_id,protocol,engine,cum_in,cum_out,updated_at)
		VALUES($1,$2,'xray','xray',0,0,$3)`, node, user, time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal("seed zero snapshot")
	}
	changed, err := metering.ImportUsage(f.ctx, tx, metering.UsageTransfer{
		UserID: user, SourceID: source, LimitBytes: limit, Strategy: "no_reset", Before: baseline, After: after,
	})
	if err != nil || !changed || !t273ReadUsage(t, tx, user).matches(after) {
		t.Fatalf("zero snapshot did not permit a valid import: changed=%t err=%s", changed, t273ErrorState(err))
	}
	if err := tx.Rollback(context.Background()); err != nil {
		t.Fatal("rollback zero snapshot import")
	}
	t273AssertUsage(t, f, user, baseline)
}

func t273AssertRepeatableReadRejected(t *testing.T, f productAccessOperator, user uuid.UUID, source string, limit *int64, baseline metering.MigrationUsage) {
	tx, err := f.pool.BeginTx(f.ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal("begin repeatable-read usage import")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	before := t273ReadUsage(t, tx, user)
	changed, err := metering.ImportUsage(f.ctx, tx, metering.UsageTransfer{
		UserID: user, SourceID: source, LimitBytes: limit, Strategy: "no_reset", Before: baseline, After: migrationUsageAdd(baseline, 23),
	})
	if changed || !errors.Is(err, metering.ErrUsageConflict) {
		t.Fatalf("repeatable-read usage import was accepted: changed=%t err=%s", changed, t273ErrorState(err))
	}
	if observed := t273ReadUsage(t, tx, user); !t273SameUsageState(before, observed) {
		t.Fatal("repeatable-read rejection changed current usage")
	}
	if err := tx.Rollback(context.Background()); err != nil {
		t.Fatal("rollback repeatable-read usage import")
	}
}

func t273AssertUserGate(t *testing.T, f productAccessOperator, user uuid.UUID, status, source string, limit *int64, strategy string) {
	t.Helper()
	var gotStatus, gotSource, gotStrategy string
	var gotLimit *int64
	var deletedAt *time.Time
	if err := f.pool.QueryRow(f.ctx, `SELECT status,source_id,traffic_limit_bytes,traffic_limit_strategy,deleted_at
		FROM users WHERE id=$1`, user).Scan(&gotStatus, &gotSource, &gotLimit, &gotStrategy, &deletedAt); err != nil {
		t.Fatal("read migration user gate")
	}
	if gotStatus != status || gotSource != source || !sameOptionalInt64(gotLimit, limit) || gotStrategy != strategy || deletedAt != nil {
		t.Fatal("migration user gate is not exact")
	}
}

func t273AssertUserExpiry(t *testing.T, f productAccessOperator, user uuid.UUID, want time.Time) {
	t.Helper()
	var got time.Time
	if err := f.pool.QueryRow(f.ctx, "SELECT expire_at FROM users WHERE id=$1", user).Scan(&got); err != nil {
		t.Fatal("read term-only user update")
	}
	if !got.UTC().Equal(want.UTC()) {
		t.Fatal("term-only user update stored the wrong expiry")
	}
}

func t273AssertUserAPI(t *testing.T, f productAccessOperator, user uuid.UUID, status string, used, lifetime int64, reset *time.Time, limit *int64) {
	t.Helper()
	code, body := f.request(t, true, http.MethodGet, "/api/users/"+user.String(), nil, f.origin)
	apiUsed := mapInt64(body, "trafficUsedBytes")
	apiLifetime := mapInt64(body, "lifetimeTrafficBytes")
	apiLimit := apiInt64(body["trafficLimitBytes"])
	if code != http.StatusOK || mapString(body, "status") != status || apiUsed != used || apiLifetime != lifetime || !sameOptionalAPIReset(t, body["lastTrafficResetAt"], reset) || !sameOptionalInt64(apiLimit, limit) {
		t.Fatal("user API usage projection is not exact")
	}
	if limit != nil && apiLimit != nil && (*apiLimit-apiUsed != *limit-used || *apiLimit-apiLifetime != *limit-lifetime) {
		t.Fatal("user API usage projection has the wrong remaining quota")
	}
}

func t273AssertConcurrentImports(t *testing.T, f productAccessOperator, left, right metering.UsageTransfer, user uuid.UUID) {
	ctx, cancel := context.WithTimeout(f.ctx, 8*time.Second)
	defer cancel()
	start := make(chan struct{})
	results := make(chan t273ImportResult, 2)
	run := func(in metering.UsageTransfer) {
		tx, err := f.pool.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			results <- t273ImportResult{err: err}
			return
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		<-start
		changed, importErr := metering.ImportUsage(ctx, tx, in)
		result := t273ImportResult{changed: changed, err: importErr}
		if importErr == nil && changed {
			result.commitErr = tx.Commit(ctx)
		}
		results <- result
	}
	go run(left)
	go run(right)
	close(start)
	first, second := <-results, <-results
	outcomes := []t273ImportResult{first, second}
	winners := 0
	conflicts := 0
	for _, result := range outcomes {
		if result.changed && result.err == nil && result.commitErr == nil {
			winners++
			continue
		}
		if !result.changed && errors.Is(result.err, metering.ErrUsageConflict) {
			conflicts++
			continue
		}
		t.Fatalf("concurrent usage import returned an unsafe result: changed=%t err=%s commit=%s", result.changed, t273ErrorState(result.err), t273ErrorState(result.commitErr))
	}
	if winners != 1 || conflicts != 1 {
		t.Fatalf("concurrent usage imports committed %d winners and returned %d conflicts", winners, conflicts)
	}
	got := t273ReadUsage(t, f.pool, user)
	if !got.matches(left.After) && !got.matches(right.After) {
		t.Fatal("concurrent usage import left neither complete winner")
	}
}

type t273ImportResult struct {
	changed   bool
	err       error
	commitErr error
}

func migrationUsageAdd(base metering.MigrationUsage, delta int64) metering.MigrationUsage {
	return metering.MigrationUsage{UsedBytes: base.UsedBytes + delta, LifetimeBytes: base.LifetimeBytes + delta, LastResetAt: base.LastResetAt}
}

func ptrInt64(v int64) *int64 { return &v }

func ptrTime(v time.Time) *time.Time { return &v }

func sameOptionalTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func sameOptionalInt64(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func sameOptionalAPIReset(t *testing.T, raw any, want *time.Time) bool {
	t.Helper()
	if want == nil {
		return raw == nil
	}
	s, ok := raw.(string)
	if !ok {
		return false
	}
	got, err := time.Parse(time.RFC3339Nano, s)
	return err == nil && got.Equal(*want)
}

func apiInt64(raw any) *int64 {
	if raw == nil {
		return nil
	}
	v := mapInt64(map[string]any{"value": raw}, "value")
	return &v
}

func t273ErrorState(err error) string {
	if err == nil {
		return "nil"
	}
	return "non-nil"
}
