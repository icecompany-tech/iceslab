package parity_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

// A trace barrier after reading the memberships lets a second connection commit
// the withdrawal before the first connection reads the squad's profile grants.
type admissionBarrier struct {
	entered          chan struct{}
	release          chan struct{}
	readOnlySnapshot bool
}
type membershipReadKey struct{}

func (b *admissionBarrier) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	sql := strings.ToLower(d.SQL)
	if strings.HasPrefix(sql, "begin ") {
		b.readOnlySnapshot = strings.Contains(sql, "repeatable read") && strings.Contains(sql, "read only")
	}
	if strings.Contains(sql, "-- name: noderostermemberships ") {
		return context.WithValue(ctx, membershipReadKey{}, true)
	}
	return ctx
}
func (b *admissionBarrier) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryEndData) {
	if d.Err != nil || ctx.Value(membershipReadKey{}) == nil {
		return
	}
	close(b.entered)
	select {
	case <-b.release:
	case <-ctx.Done():
	}
}

// One backend process serves the successive states, rereading the committed
// PostgreSQL data on every request.
func tsAdmissionsReader(t *testing.T, backend, dsn, redisAddr string) func(uuid.UUID) []subscribers.NodeAdmission {
	t.Helper()
	helper, err := filepath.Abs("node-admissions-oracle.mjs")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, "node", "--import", "tsx", helper)
	cmd.Dir = backend
	cmd.Env = []string{"DATABASE_URL=" + dsn, "REDIS_URL=redis://" + redisAddr, "JWT_SECRET=" + uuid.NewString(), "NODE_ENV=test", "LOG_LEVEL=fatal", "PUBLIC_URL=http://127.0.0.1"}
	for _, key := range []string{"PATH", "SystemRoot", "TEMP", "TMP", "TMPDIR", "HOME", "USERPROFILE", "LOCALAPPDATA"} {
		if v, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+v)
		}
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal("cannot start Fastify roster reader")
	}
	t.Cleanup(func() {
		_ = in.Close()
		if err := cmd.Wait(); err != nil && !t.Failed() {
			t.Errorf("Fastify roster reader failed: %v (deadline=%v)", err, ctx.Err())
		}
	})
	decoder := json.NewDecoder(out)
	return func(node uuid.UUID) []subscribers.NodeAdmission {
		t.Helper()
		if _, err := fmt.Fprintln(in, node.String()); err != nil {
			t.Fatal("cannot query Fastify roster reader")
		}
		var result []subscribers.NodeAdmission
		if err := decoder.Decode(&result); err != nil {
			t.Fatalf("Fastify roster response failed (deadline=%v)", ctx.Err())
		}
		return result
	}
}

func admissionsTestDB(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	dsn := os.Getenv("ADMISSIONS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("needs a separate, empty iceslab_admissions_test database")
	}

	target, err := url.Parse(dsn)
	if err != nil || target.Hostname() != "127.0.0.1" || target.Path != "/iceslab_admissions_test" {
		t.Fatal("expected the dedicated loopback admissions test database")
	}
	ctx := t.Context()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("cannot open the admissions test pool")
	}
	t.Cleanup(db.Close)
	var empty bool
	if err := db.QueryRow(ctx, "SELECT current_database()='iceslab_admissions_test' AND NOT EXISTS(SELECT FROM users) AND NOT EXISTS(SELECT FROM nodes)").Scan(&empty); err != nil || !empty {
		t.Fatal("requires empty migrated admissions fixtures")
	}
	return db, dsn
}

func TestNodeAdmissionsParity(t *testing.T) {
	backend := os.Getenv("ICESLAB_BACKEND")
	if backend == "" {
		t.Skip("requires the Fastify backend checkout")
	}
	if !filepath.IsAbs(backend) {
		t.Fatal("expected an absolute backend path")
	}
	ctx := t.Context()
	db, dsn := admissionsTestDB(t)
	redis := miniredis.RunT(t)
	readTS := tsAdmissionsReader(t, backend, dsn, redis.Addr())
	run := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	node, other := uuid.New(), uuid.New()
	groupA, groupB := uuid.New(), uuid.New()
	user, alone, inactive, past, deleted := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	pX, pH := uuid.New(), uuid.New()
	x, hy, foreign := uuid.New(), uuid.New(), uuid.New()
	hx, hh, hf := uuid.New(), uuid.New(), uuid.New()
	cascade, pos := uuid.New(), uuid.New()
	// All fixture rows are on the explicitly named disposable database. Cleanup
	// names the seeded roots; transient grants cascade with their groups.
	defer func() {
		statements := []struct {
			q   string
			ids []uuid.UUID
		}{
			{"DELETE FROM cascades WHERE id=ANY($1)", []uuid.UUID{cascade}},
			{"DELETE FROM groups WHERE id=ANY($1)", []uuid.UUID{groupA, groupB}},
			{"DELETE FROM hosts WHERE id=ANY($1)", []uuid.UUID{hx, hh, hf}},
			{"DELETE FROM profile_node_bindings WHERE id=ANY($1)", []uuid.UUID{x, hy, foreign}},
			{"DELETE FROM profiles WHERE id=ANY($1)", []uuid.UUID{pX, pH}},
			{"DELETE FROM users WHERE id=ANY($1)", []uuid.UUID{user, alone, inactive, past, deleted}},
			{"DELETE FROM nodes WHERE id=ANY($1)", []uuid.UUID{node, other}},
		}
		for _, st := range statements {
			if _, err := db.Exec(context.Background(), st.q, st.ids); err != nil {
				t.Error("admissions fixture cleanup failed")
			}
		}
	}()
	for i, n := range []uuid.UUID{node, other} {
		run("INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,$2,$3,'online','test',now())", n, fmt.Sprintf("fixture-%d", i), fmt.Sprintf("192.0.2.%d", i+1))
	}
	run("INSERT INTO groups(id,name,updated_at) VALUES($1,'squad-a',now()),($2,'squad-b',now())", groupA, groupB)
	for i, id := range []uuid.UUID{user, alone, inactive, past, deleted} {
		name := fmt.Sprintf("roster%d", i)
		run(`INSERT INTO users(id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at) VALUES($1,$2,$2,$2,'fixture','fixture','fixture','fixture',$1,now())`, id, name)
	}
	run("UPDATE users SET status='disabled' WHERE id=$1", inactive)
	run("UPDATE users SET expire_at=now()-interval '1 day' WHERE id=$1", past)
	run("UPDATE users SET deleted_at=now() WHERE id=$1", deleted)
	run("INSERT INTO profiles(id,name,protocol,config) VALUES($1,'xray','xray','{}'),($2,'hy','hysteria','{}')", pX, pH)
	run(`INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$4,$6,443,'tcp'),($2,$5,$6,444,'udp'),($3,$4,$7,443,'tcp')`, x, hy, foreign, pX, pH, node, other)
	run(`INSERT INTO hosts(id,binding_id,is_hidden,updated_at) VALUES($1,$4,true,now()),($2,$5,false,now()),($3,$6,false,now())`, hx, hh, hf, x, hy, foreign)
	run("INSERT INTO group_members(group_id,user_id) VALUES($1,$3),($2,$3),($1,$4),($1,$5),($1,$6)", groupA, groupB, user, inactive, past, deleted)
	run("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$3),($2,$3),($2,$4)", groupA, groupB, pX, pH)
	run("INSERT INTO cascades(id,name,enabled,updated_at) VALUES($1,'chain',true,now())", cascade)
	run("INSERT INTO cascade_positions(id,cascade_id,position,entry_protocol) VALUES($1,$2,0,'hysteria')", pos, cascade)
	run("INSERT INTO cascade_position_nodes(position_id,node_id) VALUES($1,$2)", pos, node)
	check := func(label string, want ...uuid.UUID) {
		t.Helper()
		rows, err := subscribers.NodeAdmissions(ctx, db, node, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 2 {
			t.Fatalf("%s: active unexpired roster size %d", label, len(rows))
		}
		for _, row := range rows {
			if row.InboundIDs == nil {
				t.Fatalf("%s: missing explicit array", label)
			}
			switch row.UserID {
			case user:
				if len(row.InboundIDs) != len(want) {
					t.Fatalf("%s: wrong number of binding IDs", label)
				}
				for _, id := range want {
					if !slices.Contains(row.InboundIDs, id) {
						t.Fatalf("%s: missing granted inbound", label)
					}
				}
			case alone:
				if len(row.InboundIDs) != 0 {
					t.Fatalf("%s: implicit membership fallback", label)
				}
			default:
				t.Fatalf("%s: unserviceable user admitted", label)
			}
		}
		ts := readTS(node)
		a, _ := json.Marshal(rows)
		b, _ := json.Marshal(ts)
		if !bytes.Equal(a, b) {
			t.Fatalf("%s: Go and Fastify admission scopes differ", label)
		}
		t.Log(label)
	}
	check("two granting squads with duplicate binding", x, hy)
	run("INSERT INTO group_cascades_off(group_id,cascade_id) VALUES($1,$2)", groupB, cascade)
	check("chain-only switch removes only the HY2 binding", x)
	run("DELETE FROM group_cascades_off WHERE group_id=$1 AND cascade_id=$2", groupB, cascade)
	run("DELETE FROM group_members WHERE group_id=$1 AND user_id=$2", groupA, user)
	check("one granting squad remains", x, hy)
	run("UPDATE nodes SET status='unreachable' WHERE id=$1", node)
	check("unreachable retains desired scope", x, hy)
	run("UPDATE nodes SET status='disabled' WHERE id=$1", node)
	check("disabled node has no desired inbounds")
	run("UPDATE nodes SET status='online' WHERE id=$1", node)
	run("INSERT INTO group_hosts(group_id,host_id) VALUES($1,$2)", groupB, hx)
	check("squad host narrowing", x)
	run("UPDATE hosts SET enabled=false WHERE id=$1", hx)
	check("disabled last reachable host")
	run("UPDATE hosts SET enabled=true WHERE id=$1", hx)
	run("DELETE FROM group_hosts WHERE group_id=$1", groupB)
	// Withdraw the final profile grants in another transaction after the reader
	// has seen memberships. It must finish the old snapshot; the next call sees [].
	barrier := &admissionBarrier{entered: make(chan struct{}), release: make(chan struct{})}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid admissions connection")
	}
	cfg.ConnConfig.Tracer = barrier
	reader, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("cannot open test reader")
	}
	defer reader.Close()
	readCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	type outcome struct {
		rows []subscribers.NodeAdmission
		err  error
	}
	result := make(chan outcome, 1)
	go func() {
		rows, err := subscribers.NodeAdmissions(readCtx, reader, node, time.Now())
		result <- outcome{rows, err}
	}()
	select {
	case <-barrier.entered:
	case <-readCtx.Done():
		t.Fatal("membership snapshot was not reached")
	}
	run("DELETE FROM group_profiles WHERE group_id=$1", groupB)
	close(barrier.release)
	before := <-result
	if before.err != nil || !barrier.readOnlySnapshot || !slices.ContainsFunc(before.rows, func(row subscribers.NodeAdmission) bool { return row.UserID == user && len(row.InboundIDs) == 2 }) {
		t.Fatal("concurrent grant withdrawal split a roster or read outside a read-only repeatable snapshot")
	}
	check("last profile grants withdrawn")
	run("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", groupB, pX)
	check("remaining squad again grants one binding", x)
	run("DELETE FROM group_members WHERE group_id=$1 AND user_id=$2", groupB, user)
	check("no memberships leaves explicit empty scope")
}
