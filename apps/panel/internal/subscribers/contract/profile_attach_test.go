package contract

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestAttachToAllTransaction(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires migrated PANEL_TEST_DATABASE_URL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	connect := func() *pgx.Conn {
		t.Helper()
		c, e := pgx.Connect(ctx, dsn)
		if e != nil {
			t.Fatal("test PostgreSQL connection failed")
		}
		return c
	}
	admin := connect()
	defer admin.Close(ctx)
	schema := pgx.Identifier{"all_attach_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
	exec := func(c *pgx.Conn, q string, args ...any) {
		t.Helper()
		if _, err := c.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(admin, "CREATE SCHEMA "+schema)
	defer func() {
		_, e := admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		if e != nil {
			t.Error(e)
		}
	}()
	exec(admin, "SET search_path TO "+schema)
	exec(admin, `CREATE TABLE groups (LIKE public.groups INCLUDING ALL);
 ALTER TABLE groups ALTER COLUMN display_order SET DEFAULT 0;
 CREATE TABLE profiles (LIKE public.profiles INCLUDING ALL);
 CREATE TABLE group_profiles (LIKE public.group_profiles INCLUDING ALL,
 FOREIGN KEY (group_id) REFERENCES groups(id), FOREIGN KEY(profile_id) REFERENCES profiles(id));
 CREATE TABLE group_members (LIKE public.group_members INCLUDING ALL);`)
	a, b := connect(), connect()
	defer a.Close(ctx)
	defer b.Close(ctx)
	exec(a, "SET search_path TO "+schema)
	exec(b, "SET search_path TO "+schema)
	begin := func(c *pgx.Conn) pgx.Tx {
		t.Helper()
		tx, e := c.Begin(ctx)
		if e != nil {
			t.Fatal(e)
		}
		return tx
	}
	checkCounts := func(wantSystem, wantProfiles, wantGrants, wantMembers int) {
		t.Helper()
		var s, p, g, m int
		if e := admin.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM groups WHERE id=$1), (SELECT COUNT(*) FROM profiles),
 (SELECT COUNT(*) FROM group_profiles WHERE group_id=$1), (SELECT COUNT(*) FROM group_members)`, uuid.MustParse(AllSquadID)).Scan(&s, &p, &g, &m); e != nil || s != wantSystem || p != wantProfiles || g != wantGrants || m != wantMembers {
			t.Fatalf("unexpected counts system=%d profiles=%d grants=%d user memberships=%d err=%v", s, p, g, m, e)
		}
	}
	insertProfile := func(tx pgx.Tx, id uuid.UUID) {
		t.Helper()
		if _, e := tx.Exec(ctx, `INSERT INTO profiles(id,name,protocol,config) VALUES($1,$2,'xray','{}')`, id, id.String()); e != nil {
			t.Fatal(e)
		}
	}

	tx := begin(a)
	if e := AttachToAll(ctx, tx, uuid.New()); e == nil {
		t.Fatal("missing profile should violate foreign key")
	}
	if e := tx.Rollback(ctx); e != nil {
		t.Fatal(e)
	}
	checkCounts(0, 0, 0, 0)
	tx = begin(a)
	first := uuid.New()
	insertProfile(tx, first)
	if e := AttachToAll(ctx, tx, first); e != nil {
		t.Fatal(e)
	}
	if e := tx.Rollback(ctx); e != nil {
		t.Fatal(e)
	}
	checkCounts(0, 0, 0, 0)

	custom := uuid.New()
	exec(admin, `INSERT INTO groups(id,name,updated_at) VALUES ($1,'All',now())`, custom)
	member := uuid.New()
	exec(admin, `INSERT INTO group_members(group_id,user_id) VALUES($1,$2)`, custom, member)
	occupied := uuid.New()
	exec(admin, `INSERT INTO groups(id,name,updated_at) VALUES ($1,'All (system)',now())`, occupied)
	tx = begin(a)
	transient := uuid.New()
	insertProfile(tx, transient)
	if e := AttachToAll(ctx, tx, transient); e == nil {
		t.Fatal("both reserved names taken; attached to an unrelated squad")
	}
	if e := tx.Rollback(ctx); e != nil {
		t.Fatal(e)
	}
	checkCounts(0, 0, 0, 1)
	exec(admin, `DELETE FROM groups WHERE id=$1`, occupied)
	txA, txB := begin(a), begin(b)
	defer txA.Rollback(ctx)
	defer txB.Rollback(ctx)
	pA, pB := uuid.New(), uuid.New()
	insertProfile(txA, pA)
	insertProfile(txB, pB)
	if e := AttachToAll(ctx, txA, pA); e != nil {
		t.Fatal(e)
	}
	wait := make(chan error, 1)
	go func() { wait <- AttachToAll(ctx, txB, pB) }()
	observed := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if e := admin.QueryRow(ctx, "SELECT $1::int=ANY(pg_blocking_pids($2::int))", int32(a.PgConn().PID()), int32(b.PgConn().PID())).Scan(&observed); e != nil {
			t.Fatal(e)
		}
		if observed {
			break
		}
		select {
		case e := <-wait:
			t.Fatalf("second writer returned before system row commit: %v", e)
		default:
		}
	}
	if !observed {
		t.Fatal("did not observe competing writer wait")
	}
	if e := txA.Commit(ctx); e != nil {
		t.Fatal(e)
	}
	if e := <-wait; e != nil {
		t.Fatal(e)
	}
	if e := txB.Commit(ctx); e != nil {
		t.Fatal(e)
	}
	checkCounts(1, 2, 2, 1)
	var ok bool
	if e := admin.QueryRow(ctx, `SELECT (SELECT name='All (system)' AND description='Default group containing every inbound. Auto-membership for new users.' FROM groups WHERE id=$1) AND EXISTS(SELECT FROM group_members WHERE group_id=$2 AND user_id=$3) AND NOT EXISTS(SELECT FROM group_profiles WHERE group_id<>$1)`, uuid.MustParse(AllSquadID), custom, member).Scan(&ok); e != nil || !ok {
		t.Fatal("repair renamed a custom group or changed existing access")
	}
	var before, after time.Time
	grantTime := func(dst *time.Time) {
		t.Helper()
		if e := admin.QueryRow(ctx, `SELECT created_at FROM group_profiles WHERE group_id=$1 AND profile_id=$2`, uuid.MustParse(AllSquadID), pA).Scan(dst); e != nil {
			t.Fatal(e)
		}
	}
	grantTime(&before)
	tx = begin(a)
	if e := AttachToAll(ctx, tx, pA); e != nil {
		t.Fatal(e)
	}
	if e := tx.Commit(ctx); e != nil {
		t.Fatal(e)
	}
	grantTime(&after)
	if !before.Equal(after) {
		t.Fatal("repeated attachment changed existing grant")
	}
}
