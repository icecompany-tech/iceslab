package productaccess_test

import (
	"errors"
	"net/url"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

func TestPersonalReceiptFencingPostgres(t *testing.T) {
	ctx := t.Context()
	tx := personalReceiptTestTx(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	user, node, binding, assignment, lease, address, xrayID := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	profile, product, group := uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO users(id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,
		amneziawg_public_key,naive_password,xray_uuid,expire_at,updated_at)
		VALUES($1,'receipt','receipt','synthetic-token','h','fixture-private','fixture-public','n',$2,$3,now())`, user, xrayID, now.Add(3*time.Minute))
	exec("INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,'fixture','192.0.2.4','online','fixture',now())", node)
	exec(`INSERT INTO profiles(id,name,protocol,config) VALUES($1,'fixture','xray','{"subprotocol":"vless"}')`, profile)
	exec("INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,9443,'tcp')", binding, profile, node)
	exec("INSERT INTO hosts(id,binding_id,updated_at) VALUES($1,$2,now())", uuid.New(), binding)
	exec("INSERT INTO groups(id,name,updated_at) VALUES($1,'receipt fixture',now())", group)
	exec("INSERT INTO group_members(group_id,user_id) VALUES($1,$2)", group, user)
	exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", group, profile)
	exec("INSERT INTO panel.product_access_products(product_id,version) VALUES($1,1)", product)
	exec("INSERT INTO panel.product_access_bindings(binding_id,product_id,node_id,profile_id,version,active) VALUES($1,$2,$3,$4,1,true)", binding, product, node, profile)
	exec(`INSERT INTO panel.exit_leases(id,operation_key,version,state,user_id,pool_id,product,protocol,candidate_id,node_id,
		public_ip,expires_at,ttl_nanos,quarantine_nanos,request_digest,resource_scope,owner_id,candidate_weight,candidate_capacity,
		candidate_healthy,candidate_confirmed,candidate_state)
		VALUES($1,'fixture-receipt',2,'active',$2,'fixture',$3,'xray',$4,$5,'192.0.2.3',$6,1,1,'fixture','personal',$2,1,1,true,true,'confirmed')`,
		lease, user.String(), product.String(), address.String(), node.String(), now.Add(3*time.Minute))
	exec(`INSERT INTO panel.product_access_assignments(id,product_id,user_id,version,denied,revoked,lease_id,lease_version,expires_at)
		VALUES($1,$2,$3,1,false,false,$4,2,$5)`, assignment, product, user, lease, now.Add(3*time.Minute))

	pending := productaccess.PersonalReceipt{
		AssignmentID: assignment, BindingID: binding, UserID: user, NodeID: node, LeaseID: lease, AddressID: address, XrayUUID: xrayID,
		AssignmentVersion: 1, BindingVersion: 1, LeaseVersion: 2, Revision: 10, ExpiresAt: now.Add(time.Minute).UnixMilli(), Pending: true,
	}
	put := func(r productaccess.PersonalReceipt) {
		t.Helper()
		if err := productaccess.PutPersonalReceipt(ctx, tx, r); err != nil {
			t.Fatalf("put personal receipt: %v", err)
		}
	}
	conflict := func(r productaccess.PersonalReceipt) {
		t.Helper()
		if err := productaccess.PutPersonalReceipt(ctx, tx, r); !errors.Is(err, productaccess.ErrConflict) {
			t.Fatalf("want conflict, got %v", err)
		}
	}
	list := func(want ...productaccess.PersonalReceipt) {
		t.Helper()
		got, err := productaccess.ListPersonalReceipts(ctx, tx)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("receipt list mismatch, count=%d, error=%v", len(got), err)
		}
	}
	drop := func(revision int64) {
		t.Helper()
		if err := productaccess.DropPersonalReceipt(ctx, tx, user, node, revision); err != nil {
			t.Fatal(err)
		}
	}
	identity := func(want uuid.UUID) {
		t.Helper()
		got, err := subscribers.PersonalSourceIdentity(ctx, tx, user, now)
		if got != want || (want == uuid.Nil && !errors.Is(err, subscribers.ErrPersonalSourceDenied)) ||
			(want != uuid.Nil && err != nil) {
			t.Fatalf("unexpected identity result: %v", err)
		}
	}

	invalidate := func(revision int64) {
		t.Helper()
		if err := productaccess.InvalidatePersonalReceipt(ctx, tx, user, node, revision); err != nil {
			t.Fatal(err)
		}
	}

	identity(xrayID)
	invalidate(pending.Revision + 1) // No record and no fence for an absent pair.
	list()
	confirmed := pending
	confirmed.Pending = false
	conflict(confirmed)
	put(pending)
	list(pending)
	conflict(pending)
	modified := confirmed
	modified.ExpiresAt--
	conflict(modified)
	modified = confirmed
	modified.Revision++
	conflict(modified)
	put(confirmed)
	list(confirmed)
	conflict(confirmed)
	conflict(pending)
	invalidate(pending.Revision - 1)
	list(confirmed)
	invalidate(pending.Revision)
	list(pending)
	conflict(confirmed) // An ACK for the identical revision and payload cannot revive it.
	invalidate(pending.Revision + 1)
	invalidated := pending
	invalidated.Revision++
	list(invalidated)
	conflict(invalidated)
	modified = invalidated
	modified.Pending = false
	conflict(modified)
	drop(pending.Revision - 1)
	list(invalidated)
	drop(invalidated.Revision)
	list()
	conflict(invalidated)
	conflict(confirmed)
	invalidate(invalidated.Revision + 1) // A withdrawn fence is not an active row.
	list()

	pending.Revision = invalidated.Revision + 1
	put(pending)
	exec("UPDATE panel.product_access_assignments SET version=2 WHERE id=$1", assignment)
	confirmed = pending
	confirmed.Pending = false
	conflict(confirmed)
	list(pending) // Keep a stale command so the worker can revoke it on the node.
	drop(pending.Revision)
	pending.AssignmentVersion = 2
	pending.Revision++
	put(pending)
	exec("UPDATE panel.product_access_bindings SET version=2 WHERE binding_id=$1", binding)
	confirmed = pending
	confirmed.Pending = false
	conflict(confirmed)
	list(pending)
	drop(pending.Revision)

	pending.BindingVersion = 2
	pending.Revision++
	put(pending)
	exec("UPDATE panel.exit_leases SET version=3 WHERE id=$1", lease)
	confirmed = pending
	confirmed.Pending = false
	conflict(confirmed)
	list(pending)
	drop(pending.Revision)
	exec("UPDATE panel.product_access_assignments SET lease_version=3,version=3 WHERE id=$1", assignment)
	pending.AssignmentVersion, pending.LeaseVersion = 3, 3
	pending.Revision++
	otherXrayID := uuid.New()
	exec("UPDATE users SET xray_uuid=$2 WHERE id=$1", user, otherXrayID)
	identity(otherXrayID)
	conflict(pending)
	pending.XrayUUID = otherXrayID
	put(pending)
	exec("UPDATE users SET status='disabled' WHERE id=$1", user)
	identity(uuid.Nil)
	confirmed = pending
	confirmed.Pending = false
	conflict(confirmed)
	list(pending)
	drop(pending.Revision + 1)
	list()
	exec("UPDATE users SET status='active' WHERE id=$1", user)
	pending.Revision++
	conflict(pending)
	pending.Revision++
	put(pending)
	list(pending)
	exec("UPDATE users SET sub_revoked_at=$2 WHERE id=$1", user, now)
	identity(uuid.Nil)
	drop(pending.Revision)
	list()

	// Persisting a personal revoke must retain the lease tombstone in Load.
	exec(`INSERT INTO panel.product_access_assignments(id,product_id,squad_id,version,denied,revoked,lease_id,lease_version,expires_at)
		VALUES($1,$2,$3,1,false,false,$4,0,$5)`, uuid.New(), product, group, uuid.Nil, now.Add(3*time.Minute))
	revokedVersion, err := productaccess.WriteAssignment(ctx, tx, productaccess.Assignment{
		ID: assignment, ProductID: product, UserID: user, LeaseID: lease, LeaseVersion: 3, Revoked: true,
		ExpiresAt: now.Add(-time.Minute),
	}, 3)
	if err != nil || revokedVersion != 4 {
		t.Fatalf("persist private revoke: %v", err)
	}
	policy, err := productaccess.Load(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	squads := []uuid.UUID{group}
	if policy.AllowedFor(user, binding, node, profile, squads, squads, now) {
		t.Fatal("reloaded policy fell back to the shared squad grant")
	}
	if !policy.AllowedFor(uuid.New(), binding, node, profile, squads, squads, now) {
		t.Fatal("control subscriber lost the same shared squad grant")
	}
}

func personalReceiptTestTx(t *testing.T) pgx.Tx {
	t.Helper()
	const database = "iceslab_personal_receipt_test"
	dsn := os.Getenv("ICESLAB_PERSONAL_RECEIPT_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a migrated synthetic receipt database on loopback")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" ||
		u.Path != "/"+database || u.RawQuery != "sslmode=disable" || u.Fragment != "" || u.Port() == "" {
		t.Fatal("expected a dedicated loopback receipt URL with sslmode=disable")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	var fresh bool
	err = tx.QueryRow(ctx, `SELECT current_database()=$1 AND inet_server_addr()='127.0.0.1'::inet
		AND to_regclass('panel.product_access_personal_receipts') IS NOT NULL
		AND NOT EXISTS (SELECT FROM users) AND NOT EXISTS (SELECT FROM nodes)
		AND NOT EXISTS (SELECT FROM panel.exit_leases)
		AND NOT EXISTS (SELECT FROM panel.product_access_personal_receipts)`, database).Scan(&fresh)
	if err != nil || !fresh {
		t.Fatalf("refusing an unexpected or nonempty receipt database: %v", err)
	}
	return tx
}
