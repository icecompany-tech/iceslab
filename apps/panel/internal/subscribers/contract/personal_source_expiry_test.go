package contract_test

import (
	"errors"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

func TestPersonalSourceGrantPostgres(t *testing.T) {
	const database = "iceslab_personal_grant_test"
	dsn := os.Getenv("ICESLAB_PERSONAL_GRANT_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a migrated disposable loopback personal grant database")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Hostname() != "127.0.0.1" ||
		u.Path != "/"+database || u.RawQuery != "sslmode=disable" || u.Fragment != "" || u.Port() == "" {
		t.Fatal("expected a dedicated loopback test database with sslmode=disable")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect to disposable test database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var safe bool
	if err := tx.QueryRow(ctx, `SELECT current_database() = $1 AND inet_server_addr() = '127.0.0.1'::inet
		AND to_regclass('panel.product_access_assignments') IS NOT NULL
		AND NOT EXISTS (SELECT FROM users)
		AND NOT EXISTS (SELECT FROM nodes)
		AND NOT EXISTS (SELECT FROM panel.product_access_products)`, database).Scan(&safe); err != nil || !safe {
		t.Fatalf("refusing a nonempty, unmigrated or unexpected database: %v", err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	user, node, group, profile, binding, product := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at)
		VALUES($1,'personal-fixture','192.0.2.21','online','synthetic',now())`, node)
	exec(`INSERT INTO users(id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,
		amneziawg_public_key,naive_password,xray_uuid,updated_at)
		VALUES($1,'private-fixture','private-fixture','synthetic-test-token','hy','fixture-private','fixture-public','nv',$2,now())`, user, uuid.New())
	exec("INSERT INTO groups(id,name,updated_at) VALUES($1,'private fixture group',now())", group)
	exec("INSERT INTO group_members(group_id,user_id) VALUES($1,$2)", group, user)
	exec(`INSERT INTO profiles(id,name,protocol,config) VALUES($1,'personal fixture','xray','{"subprotocol":"vless"}')`, profile)
	exec("INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,9443,'tcp')", binding, profile, node)
	exec("INSERT INTO hosts(id,binding_id,updated_at) VALUES($1,$2,now())", uuid.New(), binding)
	exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", group, profile)
	if _, err := productaccess.WriteProduct(ctx, tx, product, 0, []productaccess.Binding{{
		ProductID: product, BindingID: binding, NodeID: node, ProfileID: profile, Active: true,
	}}); err != nil {
		t.Fatal(err)
	}
	assignment := productaccess.Assignment{
		ID: uuid.New(), ProductID: product, UserID: user, LeaseID: uuid.New(), LeaseVersion: 1,
	}
	version, err := productaccess.WriteAssignment(ctx, tx, assignment, 0)
	if err != nil {
		t.Fatal(err)
	}
	assignment.Version = version

	early, late := now.Add(time.Minute), now.Add(time.Hour)
	for _, tc := range []struct {
		name                   string
		userExpiry             *time.Time
		assignmentExpiry, want time.Time
	}{
		{"user expires first", &early, late, early},
		{"assignment expires first", &late, early, early},
		{"both expire together", &early, early, early},
		{"only user has expiry", &early, time.Time{}, early},
		{"only assignment has expiry", nil, late, late},
		{"neither has expiry", nil, time.Time{}, time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec("UPDATE users SET expire_at=$1 WHERE id=$2", tc.userExpiry, user)
			assignment.ExpiresAt = tc.assignmentExpiry
			v, err := productaccess.WriteAssignment(ctx, tx, assignment, assignment.Version)
			if err != nil {
				t.Fatal(err)
			}
			assignment.Version = v
			got, err := subscribers.PersonalSourceGrant(ctx, tx, user, binding, node, now)
			if err != nil || got.ID != assignment.ID || got.LeaseID != assignment.LeaseID || !got.ExpiresAt.Equal(tc.want) {
				t.Fatalf("returned expiry %v, want %v: %v", got.ExpiresAt, tc.want, err)
			}
			policy, err := productaccess.Load(ctx, tx)
			if err != nil || len(policy.Assignments) != 1 || !policy.Assignments[0].ExpiresAt.Equal(tc.assignmentExpiry) {
				t.Fatalf("persisted assignment expiry changed: %v", err)
			}
		})
	}
	for _, cutoff := range []time.Time{now, now.Add(250 * time.Microsecond)} {
		exec("UPDATE users SET expire_at=$1 WHERE id=$2", cutoff, user)
		if grant, err := subscribers.PersonalSourceGrant(ctx, tx, user, binding, node, cutoff); !errors.Is(err, subscribers.ErrPersonalSourceDenied) || grant.ID != uuid.Nil {
			t.Fatalf("subscriber at its expiry still received a grant: %v", err)
		}
	}
}
