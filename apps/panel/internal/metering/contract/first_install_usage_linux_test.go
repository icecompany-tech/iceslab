//go:build linux

package contract

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	usageDatabase = "iceslab_i1_test"
	usageDelta    = int64(65536)
	usageLimit    = int64(1 << 30)
)

var usageSourcePattern = regexp.MustCompile(`^t27-usage-[0-9a-f]{32}$`)

type firstInstallUsageState struct {
	present  bool
	xmin     int64
	used     int64
	lifetime int64
	reset    *time.Time
}

func TestFirstInstallMigrationUsage(t *testing.T) {
	if os.Getenv("ICESLAB_I1_USAGE") != "1" {
		t.Skip("requires isolated --xray-migration-usage")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	usageUser, source := requireUsageEnvironment(t)
	assertUsageNamespace(t)
	port := requireUsagePort(t)
	pgUser := os.Getenv("PGUSER")
	pgPassword := os.Getenv("PGPASSWORD")
	if pgUser == "" || pgPassword == "" {
		t.Fatal("pg_virtualenv credentials missing")
	}

	config, err := pgxpool.ParseConfig("postgres://127.0.0.1:" + strconv.Itoa(port) + "/" + usageDatabase + "?sslmode=disable")
	if err != nil {
		t.Fatal("usage pool config")
	}
	config.ConnConfig.User = pgUser
	config.ConnConfig.Password = pgPassword
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal("usage pool")
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		t.Fatal("usage database unavailable")
	}
	assertUsageDatabase(t, ctx, pool, pgUser)
	assertUsageUser(t, ctx, pool, usageUser, source)

	resetAt := time.Date(2026, time.January, 1, 12, 0, 0, 123000000, time.UTC)
	initial := MigrationUsage{
		UsedBytes:     usageLimit - 2*usageDelta,
		LifetimeBytes: usageLimit - 2*usageDelta + 2*usageLimit,
		LastResetAt:   &resetAt,
	}
	final := MigrationUsage{
		UsedBytes:     usageLimit - usageDelta,
		LifetimeBytes: usageLimit - usageDelta + 2*usageLimit,
		LastResetAt:   &resetAt,
	}
	limit := usageLimit
	base := UsageTransfer{
		UserID: usageUser, SourceID: source, LimitBytes: &limit, Strategy: "no_reset",
	}

	state := readUsageState(t, ctx, pool, usageUser)
	switch {
	case !state.present || state.matches(MigrationUsage{}):
		first := base
		first.After = initial
		commitUsage(t, ctx, pool, first, true)
		second := base
		second.Before, second.After = initial, final
		commitUsage(t, ctx, pool, second, true)
		replayUsage(t, ctx, pool, base, initial, final)
	case state.matches(initial):
		delta := base
		delta.Before, delta.After = initial, final
		commitUsage(t, ctx, pool, delta, true)
		replayUsage(t, ctx, pool, base, initial, final)
	case state.matches(final):
		replayUsage(t, ctx, pool, base, initial, final)
	default:
		t.Fatal("unexpected synthetic usage state")
	}

	assertUsageState(t, ctx, pool, usageUser, final)
	assertRejectedUsage(t, ctx, pool, base, final)
}

func requireUsageEnvironment(t *testing.T) (uuid.UUID, string) {
	t.Helper()
	rawUser := os.Getenv("I1_USAGE_USER")
	user, err := uuid.Parse(rawUser)
	if err != nil || user == uuid.Nil || user.String() != rawUser {
		t.Fatal("invalid synthetic usage user")
	}
	source := os.Getenv("I1_USAGE_SOURCE")
	if !usageSourcePattern.MatchString(source) {
		t.Fatal("invalid synthetic usage source")
	}
	return user, source
}

func requireUsagePort(t *testing.T) int {
	t.Helper()
	port, err := strconv.Atoi(os.Getenv("I1_PG_PORT"))
	if err != nil || port < 1 || port > 65535 {
		t.Fatal("invalid isolated postgres port")
	}
	return port
}

func assertUsageNamespace(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Fatal("usage test must not run as root")
	}
	parent := os.Getenv("I1_PARENT_NET")
	current, err := os.Readlink("/proc/self/ns/net")
	if err != nil || parent == "" || current == parent {
		t.Fatal("usage test is not in a private network namespace")
	}
	interfaces, err := net.Interfaces()
	if err != nil || len(interfaces) != 1 || interfaces[0].Name != "lo" {
		t.Fatal("usage namespace has unexpected interfaces")
	}
	for _, args := range [][]string{{"route", "show", "table", "all", "default"}, {"-6", "route", "show", "table", "all", "default"}} {
		output, err := exec.Command("/usr/sbin/ip", args...).Output()
		if err != nil || len(strings.TrimSpace(string(output))) != 0 {
			t.Fatal("usage namespace has a default route")
		}
	}
}

func assertUsageDatabase(t *testing.T, ctx context.Context, pool *pgxpool.Pool, pgUser string) {
	t.Helper()
	var database, currentUser, address string
	var version int
	err := pool.QueryRow(ctx, `SELECT current_database(), current_user, COALESCE(host(inet_server_addr()), ''), current_setting('server_version_num')::int`).
		Scan(&database, &currentUser, &address, &version)
	if err != nil || database != usageDatabase || currentUser != pgUser || address != "127.0.0.1" || version/10000 != 16 {
		t.Fatal("usage database is not the isolated PG16 stand")
	}
}

func assertUsageUser(t *testing.T, ctx context.Context, pool *pgxpool.Pool, user uuid.UUID, source string) {
	t.Helper()
	var status, gotSource, strategy string
	var limit *int64
	var deletedAt *time.Time
	err := pool.QueryRow(ctx, `SELECT status, source_id, traffic_limit_bytes, traffic_limit_strategy, deleted_at
		FROM users WHERE id=$1`, user).Scan(&status, &gotSource, &limit, &strategy, &deletedAt)
	if err != nil || status != "disabled" || gotSource != source || limit == nil || *limit != usageLimit || strategy != "no_reset" || deletedAt != nil {
		t.Fatal("synthetic usage user gate is not exact")
	}
}

func readUsageState(t *testing.T, ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, user uuid.UUID) firstInstallUsageState {
	t.Helper()
	var state firstInstallUsageState
	var xmin string
	err := q.QueryRow(ctx, `SELECT xmin::text, used_traffic_bytes, lifetime_traffic_bytes, last_traffic_reset_at
		FROM user_traffic WHERE user_id=$1`, user).Scan(&xmin, &state.used, &state.lifetime, &state.reset)
	if errors.Is(err, pgx.ErrNoRows) {
		return state
	}
	if err != nil {
		t.Fatal("read synthetic usage state")
	}
	parsed, err := strconv.ParseInt(xmin, 10, 64)
	if err != nil {
		t.Fatal("read synthetic usage revision")
	}
	state.present, state.xmin = true, parsed
	return state
}

func (s firstInstallUsageState) matches(want MigrationUsage) bool {
	return s.present && s.used == want.UsedBytes && s.lifetime == want.LifetimeBytes && sameUsageReset(s.reset, want.LastResetAt)
}

func commitUsage(t *testing.T, ctx context.Context, pool *pgxpool.Pool, in UsageTransfer, wantChanged bool) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal("begin usage delta")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	changed, err := ImportUsage(ctx, tx, in)
	if err != nil || changed != wantChanged {
		t.Fatal("usage delta result is not exact")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal("commit usage delta")
	}
}

func replayUsage(t *testing.T, ctx context.Context, pool *pgxpool.Pool, base UsageTransfer, initial, final MigrationUsage) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal("begin usage replay")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	before := readUsageState(t, ctx, tx, base.UserID)
	in := base
	in.Before, in.After = initial, final
	changed, err := ImportUsage(ctx, tx, in)
	if err != nil || changed {
		t.Fatal("usage replay was not idempotent")
	}
	after := readUsageState(t, ctx, tx, base.UserID)
	if !after.matches(final) || before.xmin != after.xmin {
		t.Fatal("usage replay mutated the row")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal("commit usage replay")
	}
}

func assertUsageState(t *testing.T, ctx context.Context, pool *pgxpool.Pool, user uuid.UUID, want MigrationUsage) {
	t.Helper()
	state := readUsageState(t, ctx, pool, user)
	if !state.matches(want) {
		t.Fatal("synthetic usage state is not exact")
	}
}

func assertRejectedUsage(t *testing.T, ctx context.Context, pool *pgxpool.Pool, base UsageTransfer, current MigrationUsage) {
	t.Helper()
	bad := []UsageTransfer{
		{UserID: base.UserID, SourceID: base.SourceID, LimitBytes: base.LimitBytes, Strategy: base.Strategy, Before: current, After: MigrationUsage{UsedBytes: current.UsedBytes - 1, LifetimeBytes: current.LifetimeBytes, LastResetAt: current.LastResetAt}},
		{UserID: base.UserID, SourceID: base.SourceID, LimitBytes: base.LimitBytes, Strategy: base.Strategy, Before: current, After: MigrationUsage{UsedBytes: current.UsedBytes + 1, LifetimeBytes: current.UsedBytes, LastResetAt: current.LastResetAt}},
		{UserID: base.UserID, SourceID: base.SourceID, LimitBytes: base.LimitBytes, Strategy: base.Strategy, Before: current, After: MigrationUsage{UsedBytes: usageLimit + 1, LifetimeBytes: usageLimit + 1, LastResetAt: current.LastResetAt}},
		{UserID: base.UserID, SourceID: base.SourceID, LimitBytes: base.LimitBytes, Strategy: base.Strategy, Before: current, After: MigrationUsage{UsedBytes: current.UsedBytes + 1, LifetimeBytes: current.LifetimeBytes + 1, LastResetAt: ptrUsageTime(current.LastResetAt, time.Second)}},
	}
	for _, in := range bad {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal("begin rejected usage import")
		}
		changed, importErr := ImportUsage(ctx, tx, in)
		_ = tx.Rollback(context.Background())
		if changed || !errors.Is(importErr, ErrUsageConflict) {
			t.Fatal("unsafe usage import was accepted")
		}
	}
}

func ptrUsageTime(in *time.Time, d time.Duration) *time.Time {
	if in == nil {
		return nil
	}
	v := in.Add(d)
	return &v
}
