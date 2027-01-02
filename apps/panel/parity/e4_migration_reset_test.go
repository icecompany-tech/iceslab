package parity_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	metering "github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract/statspoll"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
	"github.com/jackc/pgx/v5"
)

func TestE4MigrationResetPostgres(t *testing.T) {
	withProductAccessOperator(t, func(f productAccessOperator) {
		f.login(t)

		const strategy = "day"
		slot := time.Date(2025, 6, 12, 0, 5, 0, 0, time.UTC)
		created := slot.AddDate(0, -1, 0)
		paidUntil := slot.AddDate(0, 1, 0)
		yesterday := slot.AddDate(0, 0, -1)
		type account struct {
			id     uuid.UUID
			source string
			gib    int64
			before metering.MigrationUsage
		}
		a := account{source: "t27-reset-a-" + uuid.NewString(), gib: 3,
			before: metering.MigrationUsage{UsedBytes: 31, LifetimeBytes: 211, LastResetAt: &slot}}
		b := account{source: "t27-reset-b-" + uuid.NewString(), gib: 5,
			before: metering.MigrationUsage{UsedBytes: 97, LifetimeBytes: 401, LastResetAt: &yesterday}}
		node := uuid.New()
		f.cleanup(func() {
			f.exec("DELETE FROM panel.traffic_reset_windows WHERE strategy=$1 AND slot=$2", strategy, slot)
			f.exec("DELETE FROM panel.traffic_calendar_reset_times WHERE user_hash=sha256(uuid_send($1::uuid))", b.id)
			f.exec("DELETE FROM node_user_usage_history WHERE node_id=$1", node)
			f.exec("DELETE FROM node_usage_history WHERE node_id=$1", node)
			f.exec("DELETE FROM panel.node_counter_snapshots WHERE node_id=$1", node)
			f.exec("DELETE FROM nodes WHERE id=$1", node)
			f.exec("DELETE FROM users WHERE id=ANY($1::uuid[])", []uuid.UUID{a.id, b.id})
		})

		for _, u := range []*account{&a, &b} {
			status, body := f.request(t, true, http.MethodPost, "/api/users", map[string]any{
				"username": u.source, "sourceId": u.source, "createdAt": created.Format(time.RFC3339),
				"expireAt": paidUntil.Format(time.RFC3339), "trafficLimitGb": u.gib,
				"trafficLimitStrategy": strategy, "enabledProtocols": []string{"xray"},
			}, f.origin)
			if status != http.StatusCreated {
				t.Fatalf("create migration reset subscriber: HTTP %d", status)
			}
			id, err := uuid.Parse(mapString(body, "id"))
			if err != nil || id == uuid.Nil {
				t.Fatal("create migration reset subscriber returned an invalid ID")
			}
			u.id = id
			status, body = f.request(t, true, http.MethodPut, "/api/users/"+u.id.String(), map[string]any{"status": "disabled"}, f.origin)
			if status != http.StatusOK || mapString(body, "status") != "disabled" {
				t.Fatalf("disable migration reset subscriber: HTTP %d", status)
			}
		}

		// B is reset first. The cursor must include A, even though A is skipped.
		if a.id.String() < b.id.String() {
			a.id, b.id = b.id, a.id
			a.source, b.source = b.source, a.source
			a.gib, b.gib = b.gib, a.gib
		}
		if a.id.String() <= b.id.String() {
			t.Fatal("migration reset fixture must order B before A")
		}
		for _, u := range []account{a, b} {
			t273CommitImport(t, f, metering.UsageTransfer{
				UserID: u.id, SourceID: u.source, LimitBytes: ptrInt64(u.gib << 30), Strategy: strategy, After: u.before,
			})
		}

		check := func(u account, want metering.MigrationUsage) t273UsageState {
			t.Helper()
			limit := u.gib << 30
			t273AssertUserGate(t, f, u.id, "disabled", u.source, &limit, strategy)
			t273AssertUserExpiry(t, f, u.id, paidUntil)
			var createdAt time.Time
			if err := f.pool.QueryRow(f.ctx, "SELECT created_at FROM users WHERE id=$1", u.id).Scan(&createdAt); err != nil || !createdAt.Equal(created) {
				t.Fatal("migration reset subscriber creation time changed")
			}
			state := t273ReadUsage(t, f.pool, u.id)
			if !state.matches(want) {
				t.Fatal("unexpected migration reset SQL usage")
			}
			status, body := f.request(t, true, http.MethodGet, "/api/users/"+u.id.String(), nil, f.origin)
			if status != http.StatusOK || mapString(body, "id") != u.id.String() || mapString(body, "status") != "disabled" ||
				mapString(body, "trafficLimitStrategy") != strategy || !sameOptionalInt64(apiInt64(body["trafficLimitBytes"]), &limit) ||
				mapInt64(body, "trafficUsedBytes") != want.UsedBytes || mapInt64(body, "lifetimeTrafficBytes") != want.LifetimeBytes ||
				!sameOptionalAPIReset(t, body["lastTrafficResetAt"], want.LastResetAt) ||
				!sameOptionalAPIReset(t, body["createdAt"], &created) || !sameOptionalAPIReset(t, body["expireAt"], &paidUntil) {
				t.Fatal("unexpected migration reset API projection")
			}
			return state
		}
		beforeA := check(a, a.before)
		beforeB := check(b, b.before)

		var existing bool
		if err := f.pool.QueryRow(f.ctx, "SELECT EXISTS (SELECT FROM panel.traffic_reset_windows WHERE strategy=$1)", strategy).Scan(&existing); err != nil || existing {
			t.Fatal("daily reset window must be absent before the first run")
		}
		readCompletedWindow := func() string {
			t.Helper()
			var windowSlot time.Time
			var completed bool
			var cursor *uuid.UUID
			var xmin string
			err := f.pool.QueryRow(f.ctx, `SELECT slot,completed,last_user_id,xmin::text
				FROM panel.traffic_reset_windows WHERE strategy=$1`, strategy).Scan(&windowSlot, &completed, &cursor, &xmin)
			if err != nil || !windowSlot.Equal(slot) || !completed || cursor == nil || *cursor != a.id || xmin == "" {
				t.Fatal("daily reset window did not complete at the expected slot and cursor")
			}
			return xmin
		}

		var observed migrationResetEffects
		writer := users.NewUserWriter(f.pool, &observed, kernel.FixedClock(slot.Add(time.Second)))
		count, err := writer.ResetTrafficForSchedule(f.ctx, strategy, slot)
		if err != nil || count != 1 || len(observed.events) != 1 {
			t.Fatalf("migration reset: users=%d effects=%d err=%t", count, len(observed.events), err != nil)
		}
		windowXmin := readCompletedWindow()
		event := observed.events[0]
		if event.UserID != b.id || event.TrafficResetPreviousBytes == nil || *event.TrafficResetPreviousBytes != b.before.UsedBytes ||
			event.StatusChange != nil || event.ReconcileMembership {
			t.Fatal("migration reset effect did not describe only B's prior usage")
		}

		resetB := metering.MigrationUsage{LifetimeBytes: b.before.LifetimeBytes, LastResetAt: &slot}
		if !t273SameUsageState(beforeA, check(a, a.before)) || check(b, resetB).xmin == beforeB.xmin {
			t.Fatal("migration reset rewrote A or did not write B")
		}

		f.exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at)
			VALUES($1,'t27-reset-poll','127.0.0.2:2','online',decode('00','hex'),now())`, node)
		pollAt := slot.Add(time.Minute)
		poll := statspoll.NewWriter(f.pool)
		claim, err := poll.Claim(f.ctx, node, &pollAt)
		if err != nil || claim == nil {
			t.Fatal("claim post-reset traffic observation")
		}
		err = pgx.BeginFunc(f.ctx, f.pool, func(tx pgx.Tx) error {
			state, err := poll.Apply(f.ctx, tx, *claim, statspoll.Sample{
				At: pollAt, StartedAt: pollAt, FinishedAt: pollAt, MultiplierTenths: 10,
				Users: []statspoll.User{{UserID: b.id, Protocol: "xray", Engine: "xray", BytesIn: 13}},
			}, nil)
			if err == nil && state == nil {
				return errors.New("traffic observation did not commit a receipt")
			}
			return err
		})
		if err != nil {
			t.Fatal("apply post-reset traffic observation")
		}

		afterPoll := migrationUsageAdd(resetB, 13)
		beforeReplay := check(b, afterPoll)
		if beforeReplay.online == nil || !beforeReplay.online.Equal(pollAt) {
			t.Fatal("post-reset usage did not come from the collector")
		}
		var replayEffects migrationResetEffects
		restarted := users.NewUserWriter(f.pool, &replayEffects, kernel.FixedClock(pollAt.Add(time.Second)))
		count, err = restarted.ResetTrafficForSchedule(f.ctx, strategy, slot)
		if err != nil || count != 0 || len(replayEffects.events) != 0 {
			t.Fatalf("migration reset replay: users=%d effects=%d err=%t", count, len(replayEffects.events), err != nil)
		}
		if readCompletedWindow() != windowXmin {
			t.Fatal("migration reset replay rewrote the completed daily window")
		}
		if !t273SameUsageState(beforeA, check(a, a.before)) || !t273SameUsageState(beforeReplay, check(b, afterPoll)) {
			t.Fatal("migration reset replay rewrote a traffic row")
		}
	})
}

type migrationResetEffects struct {
	events []users.UserUpdateEvent
}

func (e *migrationResetEffects) EnqueueUserUpdate(_ context.Context, _ pgx.Tx, event users.UserUpdateEvent) error {
	e.events = append(e.events, event)
	return nil
}
