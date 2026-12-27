package ipchecks

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
)

const ipChecksTestDatabase = "iceslab_ip_checks_test"

func TestIPChecksPostgres(t *testing.T) {
	dsn := os.Getenv("ICESLAB_IP_CHECKS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh loopback ICESLAB_IP_CHECKS_TEST_DATABASE_URL for iceslab_ip_checks_test")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || parsed == nil {
		t.Fatal("ICESLAB_IP_CHECKS_TEST_DATABASE_URL must be a valid URL")
	}
	port, portErr := strconv.Atoi(parsed.Port())
	if portErr != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") || parsed.Hostname() != "127.0.0.1" || port < 1 || port > 65535 || parsed.Path != "/"+ipChecksTestDatabase || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.ForceQuery {
		t.Fatal("ICESLAB_IP_CHECKS_TEST_DATABASE_URL must be a named loopback URL with an explicit port and no options")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var fresh bool
	if err := pool.QueryRow(ctx, `SELECT current_database() = $1
		AND inet_server_addr() = '127.0.0.1'::inet
		AND to_regclass('public.users') IS NULL
		AND to_regnamespace('panel') IS NULL`, ipChecksTestDatabase).Scan(&fresh); err != nil || !fresh {
		t.Fatal("refusing to bootstrap anything except the fresh dedicated loopback database")
	}
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS("../../../db/migrations"), slog.Default()); err != nil {
		t.Fatal(err)
	}

	definition := testDefinition()
	definition.Version = 1
	def := mustVersionedDefinitionFrom(t, definition)
	otherAddress := def.Definition
	otherAddress.AddressID = "ip-03"
	other, err := NewVersionedDefinition(otherAddress)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(SourceRecheckerFunc(func(_ context.Context, _ DBTX, definition VersionedDefinition, _ PathProof, now time.Time) (SourceSnapshot, error) {
		return SourceSnapshot{
			Ref: definition.Ref(), NodeID: definition.NodeID, AddressID: definition.AddressID,
			SourceIP: definition.SourceIP, PublicIP: definition.ExpectedPublicIP, RouteID: definition.RouteID,
			DNSRouteID: definition.DNSRouteID, Generation: "generation-a", Revision: "revision-a", ExpectationVersion: "0", ObservedAt: now.Add(-time.Second),
		}, nil
	}), 2)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PutDefinition(ctx, tx, def, 0); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal(err)
	}
	if err := store.PutDefinition(ctx, tx, other, 0); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	casErr := store.PutDefinition(ctx, tx, def, 0)
	_ = tx.Rollback(ctx)
	if !errors.Is(casErr, ErrVersionConflict) {
		t.Fatalf("CAS replay error=%v", casErr)
	}
	listed, err := ListDefinitions(ctx, pool, def.NodeID, def.AddressID, def.Check)
	if err != nil || len(listed) != 1 || listed[0].Ref() != def.Ref() {
		t.Fatalf("listed definitions=%+v err=%v", listed, err)
	}
	otherListed, err := ListDefinitions(ctx, pool, other.NodeID, other.AddressID, other.Check)
	if err != nil || len(otherListed) != 1 || otherListed[0].Ref() != other.Ref() {
		t.Fatalf("other listed definitions=%+v err=%v", otherListed, err)
	}
	if _, err := ListDefinitions(ctx, pool, "", def.AddressID, def.Check); !errors.Is(err, ErrInvalidDefinition) {
		t.Fatalf("invalid list error=%v", err)
	}

	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	run := validRun(t, def)
	run.Now = now
	run.Evidence.Inventory = InventoryFence{Generation: "generation-a", Revision: "revision-a", ExpectationVersion: "0"}
	for _, stale := range []InventoryFence{
		{}, {Generation: "previous", Revision: "revision-a", ExpectationVersion: "0"},
		{Generation: "generation-a", Revision: "previous", ExpectationVersion: "0"},
		{Generation: "generation-a", Revision: "revision-a", ExpectationVersion: "1"},
	} {
		replay := run
		replay.Evidence.Inventory = stale
		if _, err := saveRunWithCommit(ctx, t, pool, store, replay, now); !errors.Is(err, ErrSourceSnapshot) {
			t.Fatalf("stale run inventory error: %v", err)
		}
	}
	// PostgreSQL timestamptz stores microseconds, live Go timestamps carry nanoseconds.
	run.Result.StartedAt = run.Result.StartedAt.Add(123 * time.Nanosecond)
	run.Result.FinishedAt = run.Result.FinishedAt.Add(456 * time.Nanosecond)
	run.Evidence.Path.ObservedAt = run.Evidence.Path.ObservedAt.Add(789 * time.Nanosecond)
	slow := NewStore(SourceRecheckerFunc(func(ctx context.Context, db DBTX, def VersionedDefinition, path PathProof, at time.Time) (SourceSnapshot, error) {
		s, err := store.rechecker.Recheck(ctx, db, def, path, at)
		s.ObservedAt = at.Add(-MaxSourceSnapshotAge + 10*time.Millisecond)
		time.Sleep(25 * time.Millisecond)
		return s, err
	}), 2)
	if _, err := saveRunWithCommit(ctx, t, pool, slow, run, now); !errors.Is(err, ErrSourceSnapshot) {
		t.Fatalf("expired while waiting: %v", err)
	}
	assessment, err := saveRunWithCommit(ctx, t, pool, store, run, now)
	if err != nil || assessment.Status != StatusPass {
		t.Fatalf("save pass assessment=%+v err=%v", assessment, err)
	}
	if repeated, err := saveRunWithCommit(ctx, t, pool, store, run, now); err != nil || repeated != assessment {
		t.Fatalf("idempotent repeat=%+v err=%v", repeated, err)
	}
	readCurrent := func(s *Store, ref CheckRef, when time.Time) (Assessment, error) {
		read, beginErr := pool.Begin(ctx)
		if beginErr != nil {
			t.Fatal(beginErr)
		}
		defer func() { _ = read.Rollback(ctx) }()
		return s.CurrentAssessment(ctx, read, ref, when)
	}
	if a, err := readCurrent(store, def.Ref(), now); err != nil || a.Status != StatusPass || a.RunID != run.Result.RunID {
		t.Fatalf("missing pass: %v", err)
	}
	if a, err := readCurrent(store, def.Ref(), assessment.ExpiresAt); err != nil || a.Status != StatusStale {
		t.Fatalf("expired pass remained current: %v", err)
	}
	if _, err := readCurrent(store, other.Ref(), now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("borrowed another address observation: %v", err)
	}
	replaced := NewStore(SourceRecheckerFunc(func(ctx context.Context, db DBTX, d VersionedDefinition, path PathProof, at time.Time) (SourceSnapshot, error) {
		snap, err := store.rechecker.Recheck(ctx, db, d, path, at)
		snap.Generation = "replacement"
		return snap, err
	}), 2)
	if _, err := readCurrent(replaced, def.Ref(), now); !errors.Is(err, ErrSourceSnapshot) {
		t.Fatalf("old generation authorized: %v", err)
	}
	changed := run
	changed.Result.Status = StatusFail
	changed.Result.Reason = ReasonFailed
	if _, err := saveRunWithCommit(ctx, t, pool, store, changed, now); !errors.Is(err, ErrRunConflict) {
		t.Fatalf("changed duplicate error=%v", err)
	}

	// Reverting the expected IP must not resurrect a result from before
	// the edit. Even an ordinary new snapshot needs a new measurement
	// until the collector can prove continuity across intermediate samples.
	for _, field := range []string{"expectation", "revision"} {
		changedSource := NewStore(SourceRecheckerFunc(func(ctx context.Context, db DBTX, d VersionedDefinition, path PathProof, at time.Time) (SourceSnapshot, error) {
			snap, err := store.rechecker.Recheck(ctx, db, d, path, at)
			if field == "expectation" {
				snap.ExpectationVersion = "2"
			} else {
				snap.Revision = "newer"
			}
			return snap, err
		}), 2)
		if _, err := readCurrent(changedSource, def.Ref(), now); !errors.Is(err, ErrSourceSnapshot) {
			t.Fatalf("earlier %s admitted: %v", field, err)
		}
	}
	unknown := run
	unknown.Evidence.Path.ObservedAt = unknown.Evidence.Path.ObservedAt.Add(time.Millisecond)
	unknown.Result.RunID = "run-captcha"
	unknown.Evidence.RunID = unknown.Result.RunID
	unknown.Result.Status = StatusUnknown
	unknown.Result.Reason = ReasonCAPTCHA
	unknownAssessment, err := saveRunWithCommit(ctx, t, pool, store, unknown, now)
	if err != nil || unknownAssessment.Status != StatusUnknown || unknownAssessment.Reason != ReasonCAPTCHA || unknownAssessment.FreshPass(Requirement{Ref: def.Ref(), Mandatory: true, MaxAge: time.Hour}, now) {
		t.Fatalf("unknown result=%+v err=%v", unknownAssessment, err)
	}

	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM panel.ip_check_runs WHERE check_name=$1 AND node_id=$2 AND address_id=$3`, def.Check, def.NodeID, def.AddressID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("history rows=%d, want 2", count)
	}

	last, err := LastObservedRuns(ctx, pool, def.NodeID, def.AddressID, def.Check)
	if err != nil || len(last) != 1 || last[def.Ref()].Status != StatusUnknown || last[def.Ref()].ObservedAt.Location() != time.UTC {
		t.Fatal("latest observation absent or wrong version")
	}
	late := run
	late.Result.RunID = "delayed-success"
	late.Evidence.RunID = late.Result.RunID
	if _, err = saveRunWithCommit(ctx, t, pool, store, late, now); err != nil {
		t.Fatal(err)
	}
	late.Result.RunID = "delayed-again"
	late.Evidence.RunID = late.Result.RunID
	if _, err = saveRunWithCommit(ctx, t, pool, store, late, now); err != nil {
		t.Fatal(err)
	}
	later, err := LastObservedRuns(ctx, pool, def.NodeID, def.AddressID, def.Check)
	if err != nil || later[def.Ref()] != last[def.Ref()] {
		t.Fatal("delayed pass obscured the latest unknown result")
	}
	isolated, err := LastObservedRuns(ctx, pool, other.NodeID, other.AddressID, other.Check)
	if err != nil || len(isolated) != 0 {
		t.Fatal("observation crossed address boundary")
	}

	if a, err := readCurrent(store, def.Ref(), now); err != nil || a.Status != StatusUnknown || a.Reason != ReasonCAPTCHA {
		t.Fatalf("older pass used after captcha: %v", err)
	}

	// Publish enough versions to roll the first one out of the operator view.
	// The immutable row still exists, but a late result cannot supersede v21.
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for v := int64(2); v <= 21; v++ {
		next := definition
		next.Version = v
		if err := store.PutDefinition(ctx, tx, mustVersionedDefinitionFrom(t, next), v-1); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	history, err := ListDefinitions(ctx, pool, def.NodeID, def.AddressID, def.Check)
	if err != nil || len(history) != 20 || history[0].Version != 21 || history[19].Version != 2 {
		t.Fatal("history order or limit changed")
	}
	if _, err := readCurrent(store, def.Ref(), now); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("old definition authorized: %v", err)
	}
	run.Result.RunID = "late-v1"
	run.Evidence.RunID = run.Result.RunID
	if _, err = saveRunWithCommit(ctx, t, pool, store, run, now); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("late old run error=%v", err)
	}
}

func saveRunWithCommit(ctx context.Context, t *testing.T, pool *pgxpool.Pool, store *Store, run Run, now time.Time) (Assessment, error) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assessment, err := store.SaveRun(ctx, tx, run, now)
	if err != nil {
		_ = tx.Rollback(ctx)
		return Assessment{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return assessment, nil
}
