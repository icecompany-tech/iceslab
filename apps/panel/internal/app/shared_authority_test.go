package app

import (
	"context"
	"errors"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

func TestSharedAuthorityExactBinding(t *testing.T) {
	binding := sharedProductBinding{PoolID: "fixture-pool", ProductID: uuid.New(), Protocol: "xray"}
	product := binding.ProductID.String()
	r := exitrights.Request{PoolID: binding.PoolID, Product: product, Protocol: binding.Protocol}
	if !binding.matches(r) || (sharedProductBinding{}).matches(r) {
		t.Fatal("exact and empty binding must differ")
	}
	for _, change := range []func(*exitrights.Request){
		func(r *exitrights.Request) { r.PoolID += "-other" },
		func(r *exitrights.Request) { r.Product = strings.ToUpper(product) },
		func(r *exitrights.Request) { r.Protocol = "hysteria" },
	} {
		changed := r
		change(&changed)
		if binding.matches(changed) {
			t.Fatal("accepted a different pool, product or protocol")
		}
	}
	r.ACL.BaseProducts = map[string]bool{product: true}
	if !sharedAuthorityClaim(r) {
		t.Fatal("shared claim was rejected")
	}
	r.ACL.DeniedProducts = map[string]bool{product: true}
	if sharedAuthorityClaim(r) {
		t.Fatal("conflicting grant and revoke accepted")
	}
	r.ACL.BaseProducts = nil
	if !sharedAuthorityClaim(r) {
		t.Fatal("explicit revoke was rejected")
	}
	r.ACL.PersonalProducts = map[string]bool{product: true}
	if sharedAuthorityClaim(r) {
		t.Fatal("personal request accepted as shared")
	}
}

func TestSharedAuthorizationPostgres(t *testing.T) {
	pool := sharedAuthorityTestPool(t)
	ctx := t.Context()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	user, squad, otherSquad, profile, binding, node, product, grant := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO users(id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,enabled_protocols,updated_at)
		VALUES($1,'shared-fixture','shared-fixture','synthetic-token','fixture','fixture','fixture','fixture',$2,'["xray"]',now())`, user, uuid.New())
	exec("INSERT INTO groups(id,name,updated_at) VALUES($1,'shared fixture',now()),($2,'other fixture',now())", squad, otherSquad)
	exec("INSERT INTO group_members(group_id,user_id) VALUES($1,$3),($2,$3)", squad, otherSquad, user)
	exec("INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,'shared fixture','192.0.2.9','online','fixture',now())", node)
	exec("INSERT INTO profiles(id,name,protocol,config) VALUES($1,'shared fixture','xray','{}')", profile)
	exec("INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,9443,'tcp')", binding, profile, node)
	exec("INSERT INTO hosts(id,binding_id,updated_at) VALUES($1,$2,now())", uuid.New(), binding)
	exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", squad, profile)
	exec("INSERT INTO panel.product_access_products(product_id,version) VALUES($1,1)", product)
	exec("INSERT INTO panel.product_access_bindings(binding_id,product_id,node_id,profile_id,version,active) VALUES($1,$2,$3,$4,1,true)", binding, product, node, profile)
	exec(`INSERT INTO panel.product_access_assignments(id,product_id,squad_id,version,denied,revoked,lease_id,lease_version,expires_at)
		VALUES($1,$2,$3,1,false,false,$4,0,now()+interval '1 hour')`, grant, product, squad, uuid.Nil)

	config := sharedProductBinding{PoolID: "fixture-pool", ProductID: product, Protocol: "xray"}
	verify := sharedAuthorization(config)
	r := exitrights.Request{PoolID: config.PoolID, Product: product.String(), Protocol: config.Protocol, UserID: user.String(), SquadID: squad.String()}
	r.ACL.BaseProducts = map[string]bool{r.Product: true}
	revoke := r
	revoke.ACL.BaseProducts = nil
	revoke.ACL.DeniedProducts = map[string]bool{r.Product: true}
	check := func(request exitrights.Request, want error) {
		t.Helper()
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return verify(ctx, tx, request) })
		if !errors.Is(err, want) {
			t.Fatalf("shared authority returned %v, want %v", err, want)
		}
	}
	check(r, nil)
	// The third participant in a pool -> policy -> membership -> pool
	// cycle can be a concurrent product revocation. Reject contention at
	// the first lock, before even trying to acquire membership.
	func() {
		writer, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = writer.Rollback(ctx) }()
		if err := productaccess.Lock(ctx, writer); err != nil {
			t.Fatal(err)
		}
		bounded, stop := context.WithTimeout(ctx, 2*time.Second)
		defer stop()
		err = pgx.BeginFunc(bounded, pool, func(tx pgx.Tx) error { return verify(bounded, tx, r) })
		if !errors.Is(err, exitrights.ErrConflict) {
			t.Fatalf("busy product must return conflict: %v", err)
		}
	}()
	// Reproduce the lock order of an in-flight source delivery. The writer
	// must yield the pool row instead of waiting for the membership reader.
	reader, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() { _ = reader.Rollback(ctx) }()
		if _, err := reader.Exec(ctx, "SELECT pg_advisory_xact_lock_shared(hashtextextended($1,0))", subscribers.MembershipLockName(user)); err != nil {
			t.Fatal(err)
		}
		bounded, stop := context.WithTimeout(ctx, 2*time.Second)
		defer stop()
		err := pgx.BeginFunc(bounded, pool, func(tx pgx.Tx) error { return verify(bounded, tx, r) })
		if !errors.Is(err, exitrights.ErrConflict) {
			t.Fatalf("busy membership must return conflict: %v", err)
		}
	}()
	check(r, nil)
	store := exitrights.NewStore(pool).WithSharedAuthorization(verify)
	// A synthetic address row only: no traffic is sent to it.
	candidate := exitrights.Candidate{
		ID: "shared-fixture-address", PoolID: r.PoolID, NodeID: node.String(), PublicIP: "8.8.4.4",
		Scope: exitrights.ScopeShared, State: exitrights.AddressConfirmed, Healthy: true, Confirmed: true,
		Weight: 1, Capacity: 2, SoftLimit: 1,
	}
	poolPolicy := exitrights.SharedPoolPolicy{PoolID: r.PoolID, Defaults: exitrights.SharedLimits{Soft: 1, Hard: 2}}
	if _, err := store.ConfigureSharedPool(ctx, r.PoolID, 0, []exitrights.Candidate{candidate}, nil, poolPolicy); err != nil {
		t.Fatalf("configure shared pool: %v", err)
	}
	slot, err := store.AssignShared(ctx, r)
	if err != nil || slot.CandidateID != candidate.ID {
		t.Fatalf("assign shared slot: %v", err)
	}
	exec("UPDATE nodes SET status = $2 WHERE id = $1", node, "disabled")
	check(r, exitrights.ErrNoAccess)
	exec("UPDATE nodes SET status = $2 WHERE id = $1", node, "online")
	check(revoke, exitrights.ErrNoAccess)
	wrongSquad := r
	wrongSquad.SquadID = otherSquad.String()
	check(wrongSquad, exitrights.ErrNoAccess)
	wrongUser := r
	wrongUser.UserID = uuid.NewString()
	check(wrongUser, exitrights.ErrNoAccess)
	slot = checkSharedSlotRelease(t, store, exec, user, slot, r, revoke)

	// A separate current squad's deny wins even if that squad has no host.
	deny := uuid.New()
	exec(`INSERT INTO panel.product_access_assignments(id,product_id,squad_id,version,denied,revoked,lease_id,lease_version,expires_at)
		VALUES($1,$2,$3,1,true,false,$4,0,now()+interval '1 hour')`, deny, product, otherSquad, uuid.Nil)
	check(r, exitrights.ErrNoAccess)
	check(revoke, nil)
	if _, err := store.AssignShared(ctx, r); !errors.Is(err, exitrights.ErrNoAccess) {
		t.Fatalf("shared assignment under deny: %v", err)
	}
	state, err := store.ReadSharedPool(ctx, r.PoolID)
	if err != nil || !slices.Equal(state.Assignments, []exitrights.Assignment{slot}) {
		t.Fatalf("deny must retain the exact slot until explicit revoke: %v", err)
	}
	exec("UPDATE users SET status='disabled' WHERE id=$1", user)
	state, err = store.RevokeShared(ctx, r.PoolID, state.Revision, []exitrights.Assignment{slot}, []exitrights.Request{revoke})
	if err != nil || len(state.Assignments) != 0 {
		t.Fatalf("shared revoke did not release the slot: %v", err)
	}
	exec("UPDATE users SET status='active' WHERE id=$1", user)
	exec("UPDATE panel.product_access_assignments SET revoked=true WHERE id=$1", deny)
	leased := uuid.New()
	exec(`INSERT INTO panel.product_access_assignments(id,product_id,user_id,version,denied,revoked,lease_id,lease_version,expires_at)
		VALUES($1,$2,$3,1,false,false,$4,1,now()+interval '1 hour')`, leased, product, user, uuid.New())
	check(r, exitrights.ErrNoAccess)
	if _, err := store.AssignShared(ctx, r); !errors.Is(err, exitrights.ErrNoAccess) {
		t.Fatalf("ordinary shared assignment fell back from a personal entitlement: %v", err)
	}
	exec("UPDATE panel.product_access_assignments SET revoked=true, expires_at=now()-interval '1 hour' WHERE id=$1", leased)
	check(r, exitrights.ErrNoAccess)
	check(revoke, exitrights.ErrNoAccess)
	// Fixture-only cleanup of the lease tombstone leaves the base grant.
	exec("DELETE FROM panel.product_access_assignments WHERE id=$1", leased)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := verify(ctx, tx, r); err != nil {
		t.Fatalf("recheck grant before concurrent writer: %v", err)
	}
	for _, lock := range []func(pgx.Tx) error{
		func(other pgx.Tx) error { return productaccess.Lock(ctx, other) },
		func(other pgx.Tx) error { return subscribers.LockMembership(ctx, other, user) },
		func(other pgx.Tx) error {
			_, err := other.Exec(ctx, "UPDATE hosts SET enabled=false WHERE binding_id=$1", binding)
			return err
		},
		func(other pgx.Tx) error {
			_, err := other.Exec(ctx, "UPDATE profiles SET enabled=false WHERE id=$1", profile)
			return err
		},
		func(other pgx.Tx) error {
			_, err := other.Exec(ctx, "UPDATE profile_node_bindings SET enabled=false WHERE id=$1", binding)
			return err
		},
		func(other pgx.Tx) error {
			_, err := other.Exec(ctx, "UPDATE nodes SET status='offline' WHERE id=$1", node)
			return err
		},
	} {
		other, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := other.Exec(ctx, "SET LOCAL lock_timeout = '100ms'"); err != nil {
			_ = other.Rollback(ctx)
			t.Fatal(err)
		}
		err = lock(other)
		_ = other.Rollback(ctx)
		var dbErr interface{ SQLState() string }
		if !errors.As(err, &dbErr) || dbErr.SQLState() != "55P03" {
			t.Fatalf("writer lock must wait until authorization commits: %v", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	exec("DELETE FROM group_members WHERE group_id=$1 AND user_id=$2", squad, user)
	check(r, exitrights.ErrNoAccess)
	check(revoke, exitrights.ErrNoAccess)
	exec(`INSERT INTO panel.product_access_assignments(id,product_id,user_id,version,denied,revoked,lease_id,lease_version,expires_at)
		VALUES($1,$2,$3,1,true,false,$4,0,now()+interval '1 hour')`, uuid.New(), product, user, uuid.Nil)
	check(revoke, nil)
	checkSharedCascadeRace(t, pool, binding, node, profile)
}

func checkSharedCascadeRace(t *testing.T, pool *pgxpool.Pool, binding, node, profile uuid.UUID) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	writer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(t.Context()) }()
	cascade, position := uuid.New(), uuid.New()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := writer.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	// Same node fence as topology/cascades.LockCascadeNodes.
	exec("SELECT id FROM nodes WHERE id=$1 FOR NO KEY UPDATE", node)
	exec("INSERT INTO cascades(id,name,enabled,updated_at) VALUES($1,$2,true,now())", cascade, cascade.String())
	exec("INSERT INTO cascade_positions(id,cascade_id,position,entry_protocol,link_protocol) VALUES($1,$2,0,'xray','vless')", position, cascade)
	exec("INSERT INTO cascade_position_nodes(position_id,node_id) VALUES($1,$2)", position, node)

	reader, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	pid := int64(reader.Conn().PgConn().PID())
	type outcome struct {
		allowed bool
		err     error
	}
	result := make(chan outcome, 1)
	go func() {
		ok, err := productaccess.LockSharedDirect(ctx, reader, binding, node, profile, nil)
		_ = reader.Rollback(t.Context())
		result <- outcome{ok, err}
	}()
	for {
		var blocked bool
		if err := writer.QueryRow(ctx, "SELECT pg_backend_pid() = ANY(pg_blocking_pids($1::int))", pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("reader did not reach the node lock")
		case <-result:
			t.Fatal("reader bypassed concurrent cascade writer")
		case <-time.After(5 * time.Millisecond):
		}
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got := <-result
	if got.err != nil || got.allowed {
		t.Fatalf("cascade entry became eligible after lock wait: allowed=%t err=%v", got.allowed, got.err)
	}
}

func checkSharedSlotRelease(t *testing.T, store *exitrights.Store, exec func(string, ...any), user uuid.UUID,
	slot exitrights.Assignment, grant, revoke exitrights.Request,
) exitrights.Assignment {
	t.Helper()
	ctx := t.Context()
	for _, tc := range []struct {
		name, update string
		release      bool
	}{
		{"active without deny", "", false},
		{"missing subscriber", "UPDATE users SET deleted_at=now() WHERE id=$1", false},
		{"temporary limit", "UPDATE users SET status='limited' WHERE id=$1", false},
		{"missing protocol", "UPDATE users SET enabled_protocols='[\"hysteria\"]' WHERE id=$1", false},
		{"disabled", "UPDATE users SET status='disabled' WHERE id=$1", true},
		{"expired status", "UPDATE users SET status='expired' WHERE id=$1", true},
		{"expired before status refresh", "UPDATE users SET expire_at=now() WHERE id=$1", true},
		{"revoked subscription", "UPDATE users SET sub_revoked_at=now() WHERE id=$1", true},
	} {
		if tc.update != "" {
			exec(tc.update, user)
			if _, err := store.AssignShared(ctx, grant); !errors.Is(err, exitrights.ErrNoAccess) {
				t.Fatalf("%s allowed grant replay: %v", tc.name, err)
			}
		}
		before, err := store.ReadSharedPool(ctx, grant.PoolID)
		if err != nil || !slices.Equal(before.Assignments, []exitrights.Assignment{slot}) {
			t.Fatalf("%s did not retain the exact slot: %v", tc.name, err)
		}
		_, err = store.RevokeShared(ctx, grant.PoolID, before.Revision, before.Assignments, []exitrights.Request{revoke})
		if tc.release && err != nil || !tc.release && !errors.Is(err, exitrights.ErrNoAccess) {
			t.Fatalf("%s expected release=%t, got %v", tc.name, tc.release, err)
		}
		after, err := store.ReadSharedPool(ctx, grant.PoolID)
		if err != nil {
			t.Fatal(err)
		}
		if tc.release {
			if len(after.Assignments) != 0 || after.Revision != before.Revision+1 {
				t.Fatalf("%s failed to free one slot", tc.name)
			}
		} else if after.Revision != before.Revision || !slices.Equal(after.Assignments, before.Assignments) {
			t.Fatalf("%s mutated a slot without confirmed termination", tc.name)
		}
		exec(`UPDATE users SET status='active',expire_at=NULL,sub_revoked_at=NULL,
			deleted_at=NULL,enabled_protocols='["xray"]' WHERE id=$1`, user)
		if tc.release {
			slot, err = store.AssignShared(ctx, grant)
			if err != nil {
				t.Fatalf("%s could not reassign after reactivation: %v", tc.name, err)
			}
		}
	}
	return slot
}

func sharedAuthorityTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	const database = "iceslab_shared_auth_test"
	dsn := os.Getenv("ICESLAB_SHARED_AUTH_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a migrated dedicated loopback shared authority database")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" ||
		u.Port() == "" || u.Path != "/"+database || u.RawQuery != "sslmode=disable" || u.Fragment != "" {
		t.Fatal("expected a dedicated loopback shared authority URL with sslmode=disable")
	}
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal("open synthetic shared authority database")
	}
	t.Cleanup(pool.Close)
	var fresh bool
	err = pool.QueryRow(t.Context(), `SELECT current_database()=$1 AND inet_server_addr()='127.0.0.1'::inet
		AND NOT EXISTS (SELECT FROM users) AND NOT EXISTS (SELECT FROM nodes)
		AND NOT EXISTS (SELECT FROM panel.product_access_products)`, database).Scan(&fresh)
	if err != nil || !fresh {
		t.Fatalf("refusing a nonempty or unexpected database: %v", err)
	}
	return pool
}
