package contract_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

func awgTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("PANEL_TEST_DATABASE_URL is required")
		}
		t.Skip("PANEL_TEST_DATABASE_URL is not set")
	}
	db, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

type awgFixtureDB interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func awgExec(t *testing.T, db awgFixtureDB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func awgCleanup(t *testing.T, db awgFixtureDB, query string, id uuid.UUID) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := db.Exec(ctx, query, id); err != nil {
			t.Errorf("clean up AWG fixture: %v", err)
		}
	})
}

func awgProfile(t *testing.T, db *pgxpool.Pool, config string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	awgExec(t, db, "INSERT INTO profiles (id,name,protocol,config) VALUES ($1,$2,'amneziawg',$3)", id, id.String(), config)
	awgCleanup(t, db, "DELETE FROM profiles WHERE id=$1", id)
	return id
}

func awgPerson(t *testing.T, db *pgxpool.Pool) uuid.UUID {
	t.Helper()
	id := uuid.New()
	awgExec(t, db, `INSERT INTO users (id,short_id,username,status,subscription_token,hysteria_password,
		amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at)
		VALUES ($1,$2,$3,'active',$3,'fixture','fixture','fixture','fixture',$1,now())`, id, id.String()[:8], id.String())
	awgCleanup(t, db, "DELETE FROM users WHERE id=$1", id)
	return id
}

func awgAllocate(ctx context.Context, db *pgxpool.Pool, user uuid.UUID, requests ...subscribers.AWGPeerRequest) (map[uuid.UUID]subscribers.AWGPeerAllocation, error) {
	var result map[uuid.UUID]subscribers.AWGPeerAllocation
	err := pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var err error
		result, err = subscribers.AllocateAWGPeers(ctx, tx, user, requests)
		return err
	})
	return result, err
}

func awgRequest(id uuid.UUID, subnet string) subscribers.AWGPeerRequest {
	return subscribers.AWGPeerRequest{ProfileID: id, Subnet: subnet}
}

func checkAWG(t *testing.T, got subscribers.AWGPeerAllocation, state subscribers.AWGPeerState, ip string) {
	t.Helper()
	if got.State != state || got.IP != ip {
		t.Errorf("AWG allocation = %+v, want %s %q", got, state, ip)
	}
}

func TestAWGPeerStableScopeAndSubnet(t *testing.T) {
	db := awgTestPool(t)
	ctx := t.Context()
	profile := awgProfile(t, db, `{"subnet":"010.120.000.006/29"}`)
	fallback := awgProfile(t, db, `{}`)
	invalid := awgProfile(t, db, `{"subnet":"9.8.7.6/31"}`)
	a, b, c, d := awgPerson(t, db), awgPerson(t, db), awgPerson(t, db), awgPerson(t, db)
	old := awgRequest(profile, "10.120.0.0/29")
	equivalent := awgRequest(profile, "10.120.0.6/29")
	next := awgRequest(profile, "192.0.2.5/30")

	allocate := func(user uuid.UUID, requests ...subscribers.AWGPeerRequest) map[uuid.UUID]subscribers.AWGPeerAllocation {
		t.Helper()
		got, err := awgAllocate(ctx, db, user, requests...)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := allocate(a, equivalent, awgRequest(fallback, ""), old, awgRequest(invalid, "9.8.7.6/31"))
	checkAWG(t, got[profile], subscribers.AWGPeerReady, "10.120.0.2")
	checkAWG(t, got[fallback], subscribers.AWGPeerReady, "10.66.66.2")
	checkAWG(t, got[invalid], subscribers.AWGPeerUnavailable, "")
	checkAWG(t, allocate(b, old, next)[profile], subscribers.AWGPeerUnavailable, "")
	checkAWG(t, allocate(b, old)[profile], subscribers.AWGPeerReady, "10.120.0.3")
	checkAWG(t, allocate(b, equivalent)[profile], subscribers.AWGPeerReady, "10.120.0.3")

	var peerID uuid.UUID
	if err := db.QueryRow(ctx, "SELECT id FROM amneziawg_peers WHERE profile_id=$1 AND user_id=$2", profile, a).Scan(&peerID); err != nil {
		t.Fatal(err)
	}
	squad := uuid.New()
	awgExec(t, db, "INSERT INTO groups (id,name,updated_at) VALUES ($1,$2,now())", squad, squad.String())
	awgCleanup(t, db, "DELETE FROM groups WHERE id=$1", squad)
	awgExec(t, db, "INSERT INTO group_members(group_id,user_id) VALUES ($1,$2)", squad, a)
	awgExec(t, db, "DELETE FROM group_members WHERE group_id=$1 AND user_id=$2", squad, a)
	var peerAfter uuid.UUID
	if err := db.QueryRow(ctx, "SELECT id FROM amneziawg_peers WHERE profile_id=$1 AND user_id=$2", profile, a).Scan(&peerAfter); err != nil || peerAfter != peerID {
		t.Fatalf("revocation changed the reserved peer: %v", err)
	}

	awgExec(t, db, `UPDATE profiles SET config='{"subnet":"192.0.2.4/30"}' WHERE id=$1`, profile)
	checkAWG(t, allocate(c, old)[profile], subscribers.AWGPeerUnavailable, "")
	checkAWG(t, allocate(a, next)[profile], subscribers.AWGPeerOutsideSubnet, "")
	checkAWG(t, allocate(c, next)[profile], subscribers.AWGPeerReady, "192.0.2.6")
	checkAWG(t, allocate(d, next)[profile], subscribers.AWGPeerExhausted, "")
	awgExec(t, db, `UPDATE profiles SET config='{"subnet":"10.120.0.0/29"}' WHERE id=$1`, profile)
	checkAWG(t, allocate(a, old)[profile], subscribers.AWGPeerReady, "10.120.0.2")
	if err := db.QueryRow(ctx, "SELECT id FROM amneziawg_peers WHERE profile_id=$1 AND user_id=$2", profile, a).Scan(&peerAfter); err != nil || peerAfter != peerID {
		t.Fatalf("subnet changes rewrote the reserved peer: %v", err)
	}
	awgExec(t, db, "DELETE FROM amneziawg_peers WHERE profile_id=$1 AND user_id=$2", profile, b)
	checkAWG(t, allocate(d, old)[profile], subscribers.AWGPeerReady, "10.120.0.3")
	awgExec(t, db, "UPDATE profiles SET enabled=false WHERE id=$1", profile)
	checkAWG(t, allocate(d, old)[profile], subscribers.AWGPeerUnavailable, "")
}

func TestAWGPeerConcurrentGoAllocators(t *testing.T) {
	db := awgTestPool(t)
	p1 := awgProfile(t, db, `{"subnet":"10.122.0.0/28"}`)
	p2 := awgProfile(t, db, `{"subnet":"10.123.0.0/28"}`)
	a, b := awgRequest(p1, "10.122.0.0/28"), awgRequest(p2, "10.123.0.0/28")
	people := make([]uuid.UUID, 6)
	for i := range people {
		people[i] = awgPerson(t, db)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	start := make(chan struct{})
	type answer struct {
		user uuid.UUID
		data map[uuid.UUID]subscribers.AWGPeerAllocation
		err  error
	}
	results := make(chan answer, 2*len(people))
	var started sync.WaitGroup
	for _, user := range people {
		for _, request := range [][2]subscribers.AWGPeerRequest{{a, b}, {b, a}} {
			started.Go(func() {
				<-start
				data, err := awgAllocate(ctx, db, user, request[:]...)
				results <- answer{user, data, err}
			})
		}
	}
	close(start)
	started.Wait()
	close(results)
	got := map[uuid.UUID]map[uuid.UUID]subscribers.AWGPeerAllocation{}
	for r := range results {
		if r.err != nil {
			t.Fatal(r.err)
		}
		if seen := got[r.user]; seen != nil && (seen[p1] != r.data[p1] || seen[p2] != r.data[p2]) {
			t.Fatal("a repeat for the same user changed its reservation")
		}
		got[r.user] = r.data
	}
	for i, id := range []uuid.UUID{p1, p2} {
		var ips []string
		for _, r := range got {
			if r[id].State != subscribers.AWGPeerReady {
				t.Fatal("valid concurrent request did not reserve its peer")
			}
			ips = append(ips, r[id].IP)
		}
		slices.Sort(ips)
		want := make([]string, len(people))
		for j := range want {
			want[j] = fmt.Sprintf("10.%d.0.%d", 122+i, j+2)
		}
		if !slices.Equal(ips, want) {
			t.Errorf("concurrent address set = %v, want %v", ips, want)
		}
	}
}

// AWG writes from Fastify do not take the Go pool lock. Use a transaction
// that holds the shared unique-index slot until the Go insert is known to wait.
func awgRaceLegacyInsert(t *testing.T, db *pgxpool.Pool, request subscribers.AWGPeerRequest, legacyUser, goUser uuid.UUID, legacyIP, wantIP string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	legacy, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = legacy.Rollback(context.Background()) }()
	awgExec(t, legacy, "INSERT INTO amneziawg_peers(id,profile_id,user_id,ip) VALUES($1,$2,$3,$4)", uuid.New(), request.ProfileID, legacyUser, legacyIP)
	goTx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = goTx.Rollback(context.Background()) }()
	parent, pid := legacy.Conn().PgConn().PID(), goTx.Conn().PgConn().PID()
	type outcome struct {
		peers map[uuid.UUID]subscribers.AWGPeerAllocation
		err   error
	}
	answer := make(chan outcome, 1)
	go func() {
		got, err := subscribers.AllocateAWGPeers(ctx, goTx, goUser, []subscribers.AWGPeerRequest{request})
		answer <- outcome{got, err}
	}()
	var blocked bool
	var lookupErr error
	deadline, stop := context.WithTimeout(ctx, 4*time.Second)
	for !blocked && deadline.Err() == nil {
		lookupErr = db.QueryRow(deadline, "SELECT $1::int=ANY(pg_blocking_pids($2::int))", parent, pid).Scan(&blocked)
		if lookupErr != nil {
			break
		}
		if !blocked {
			time.Sleep(20 * time.Millisecond)
		}
	}
	stop()
	commitErr := legacy.Commit(ctx)
	got := <-answer
	if !blocked || lookupErr != nil || commitErr != nil || got.err != nil {
		t.Fatalf("legacy index collision unresolved: blocked=%t, lookup=%v, commit=%v, allocation=%v", blocked, lookupErr, commitErr, got.err)
	}
	checkAWG(t, got.peers[request.ProfileID], subscribers.AWGPeerReady, wantIP)
	if err := goTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestAWGPeerLegacyWriterAndLockDeadline(t *testing.T) {
	db := awgTestPool(t)
	ctx := t.Context()
	profile := awgProfile(t, db, `{"subnet":"10.124.0.0/29"}`)
	a, b, c := awgPerson(t, db), awgPerson(t, db), awgPerson(t, db)
	req := awgRequest(profile, "10.124.0.0/29")

	awgRaceLegacyInsert(t, db, req, a, b, "10.124.0.2", "10.124.0.3")
	awgRaceLegacyInsert(t, db, req, c, c, "10.124.0.4", "10.124.0.4")

	edit, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = edit.Rollback(context.Background()) }()
	awgExec(t, edit, `UPDATE profiles SET config='{"subnet":"10.125.0.0/29"}' WHERE id=$1`, profile)
	timeout, stop := context.WithTimeout(ctx, 250*time.Millisecond)
	now := time.Now()
	_, err = awgAllocate(timeout, db, b, req)
	stop()
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(now) > 2*time.Second {
		t.Fatalf("profile update wait did not honor the caller deadline: %v", err)
	}
	lockWait := time.Now()
	err = pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('lock_timeout', '500ms', true), set_config('statement_timeout', '2s', true)"); err != nil {
			return err
		}
		_, err := subscribers.AllocateAWGPeers(ctx, tx, b, []subscribers.AWGPeerRequest{req})
		return err
	})
	var lockErr *pgconn.PgError
	if !errors.As(err, &lockErr) || lockErr.Code != "55P03" || time.Since(lockWait) > 2*time.Second {
		t.Fatalf("server lock_timeout did not bound peer reservation: %v", err)
	}

	if err := edit.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	result, err := awgAllocate(ctx, db, b, req)
	if err != nil {
		t.Fatal(err)
	}
	checkAWG(t, result[profile], subscribers.AWGPeerUnavailable, "")
	result, err = awgAllocate(ctx, db, b, awgRequest(profile, "10.125.0.1/29"))
	if err != nil {
		t.Fatal(err)
	}
	checkAWG(t, result[profile], subscribers.AWGPeerOutsideSubnet, "")
}
