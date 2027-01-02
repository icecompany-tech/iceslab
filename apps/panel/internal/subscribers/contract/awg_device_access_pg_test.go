package contract_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

func TestAWGDeviceAccessPostgres(t *testing.T) {
	ctx := t.Context()
	db := productAdmissionsDB(t)
	user, node, squad, profile, binding, host := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatalf("write synthetic AWG fixture: %v", err)
		}
	}
	checkLocked := func() {
		t.Helper()
		err := pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
			if err := subscribers.LockAWGDeviceAccess(ctx, tx, user, profile, binding, node); err != nil {
				return err
			}
			return subscribers.CheckAWGDeviceAccess(ctx, tx, user, profile, binding, node)
		})
		if err != nil {
			t.Fatalf("locked AWG receipt authorization: %v", err)
		}
	}
	check := func(deny bool) {
		t.Helper()
		err := pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			return subscribers.CheckAWGDeviceAccess(ctx, tx, user, profile, binding, node)
		})
		if deny && !errors.Is(err, subscribers.ErrAWGDeviceAccessDenied) || !deny && err != nil {
			t.Fatalf("AWG device access (want denial=%t): %v", deny, err)
		}
	}
	exec(`INSERT INTO users(id,short_id,username,subscription_token,status,enabled_protocols,
		hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at)
		VALUES($1,'t14d','t14d','t14d','active','["amneziawg"]','fixture','','','fixture',$1,now())`, user)
	exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,last_inbound_sync_at,updated_at)
		VALUES($1,'t14d','192.0.2.14','online','fixture',now(),now())`, node)
	exec("INSERT INTO groups(id,name,updated_at) VALUES($1,'t14d',now())", squad)
	exec("INSERT INTO profiles(id,name,protocol,config) VALUES($1,'t14d','amneziawg','{\"subnet\":\"10.66.66.0/24\"}')", profile)
	exec(`INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport)
		VALUES($1,$2,$3,51820,'udp')`, binding, profile, node)
	exec("INSERT INTO hosts(id,binding_id,updated_at) VALUES($1,$2,now())", host, binding)
	exec("INSERT INTO group_members(group_id,user_id) VALUES($1,$2)", squad, user)
	exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", squad, profile)
	check(false)

	exec("UPDATE hosts SET enabled=false WHERE id=$1", host)
	check(true)
	exec("UPDATE hosts SET enabled=true WHERE id=$1", host)
	check(false)

	exec("UPDATE profile_node_bindings SET transport='tcp' WHERE id=$1", binding)
	check(true)
	otherProfile, otherBinding := uuid.New(), uuid.New()
	exec("INSERT INTO profiles(id,name,protocol,config) VALUES($1,'t14d other profile','xray','{}')", otherProfile)
	exec("INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,51820,'udp')", otherBinding, otherProfile, node)
	check(true)
	exec("UPDATE profile_node_bindings SET transport='tcp',port=51821 WHERE id=$1", otherBinding)
	exec("UPDATE profile_node_bindings SET transport='udp' WHERE id=$1", binding)
	exec("UPDATE profile_node_bindings SET port=51820 WHERE id=$1", otherBinding)
	check(false)
	checkLocked()

	t.Run("product readers share the writer fence", func(t *testing.T) {
		for _, exclusive := range []bool{false, true} {
			holder, err := db.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if exclusive {
				err = productaccess.Lock(ctx, holder)
			} else {
				_, err = holder.Exec(ctx, "SELECT pg_advisory_xact_lock_shared(hashtextextended('iceslab.product-access', 0))")
			}
			if err != nil {
				t.Fatalf("prepare product fence: %v", err)
			}
			err = pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
				return subscribers.LockAWGDeviceAccess(ctx, tx, user, profile, binding, node)
			})
			if exclusive && !errors.Is(err, subscribers.ErrAWGDeviceAccessBusy) || !exclusive && err != nil {
				t.Fatalf("unexpected result for exclusive fence=%t: %v", exclusive, err)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
		}
	})
	t.Run("receipt lock distinguishes contention from denial", func(t *testing.T) {
		for _, mutation := range []struct {
			name, sql string
			args      []any
		}{
			{"membership delete", "DELETE FROM group_members WHERE user_id=$1 AND group_id=$2", []any{user, squad}},
			{"profile grant delete", "DELETE FROM group_profiles WHERE group_id=$1 AND profile_id=$2", []any{squad, profile}},
			{"host disable", "UPDATE hosts SET enabled=false WHERE id=$1", []any{host}},
			{"binding disable", "UPDATE profile_node_bindings SET enabled=false WHERE id=$1", []any{binding}},
			{"node disable", "UPDATE nodes SET status='disabled' WHERE id=$1", []any{node}},
			{"protocol removal", "UPDATE users SET enabled_protocols='[]' WHERE id=$1", []any{user}},
		} {
			t.Run(mutation.name, func(t *testing.T) {
				writer, err := db.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = writer.Rollback(ctx) }()
				if _, err := writer.Exec(ctx, mutation.sql, mutation.args...); err != nil {
					t.Fatalf("prepare competing AWG change: %v", err)
				}
				err = pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
					return subscribers.LockAWGDeviceAccess(ctx, tx, user, profile, binding, node)
				})
				if !errors.Is(err, subscribers.ErrAWGDeviceAccessBusy) {
					t.Fatalf("expected contention without waiting for the other writer: %v", err)
				}
			})
		}
	})
	exec("DELETE FROM group_members WHERE group_id=$1 AND user_id=$2", squad, user)
	check(true)
	exec("INSERT INTO group_members(group_id,user_id) VALUES($1,$2)", squad, user)
	check(false)

	exec("UPDATE users SET traffic_limit_bytes=100 WHERE id=$1", user)
	exec(`INSERT INTO user_traffic(user_id,used_traffic_bytes) VALUES($1,100)
		ON CONFLICT(user_id) DO UPDATE SET used_traffic_bytes=EXCLUDED.used_traffic_bytes`, user)
	check(true)
	exec("UPDATE user_traffic SET used_traffic_bytes=99 WHERE user_id=$1", user)
	check(false)

	exec("UPDATE profile_node_bindings SET overrides='{\"subnet\":\"10.66.66.1/24\"}' WHERE id=$1", binding)
	check(true)
	exec("UPDATE profile_node_bindings SET overrides=NULL WHERE id=$1", binding)
	check(false)

	product := uuid.New()
	exec("INSERT INTO panel.product_access_products(product_id,version) VALUES($1,1)", product)
	exec(`INSERT INTO panel.product_access_bindings(binding_id,product_id,node_id,profile_id,version,active)
		VALUES($1,$2,$3,$4,1,true)`, binding, product, node, profile)
	check(true)
	exec("UPDATE panel.product_access_bindings SET active=false WHERE binding_id=$1", binding)
	check(true)

	var peers int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM amneziawg_peers WHERE user_id=$1", user).Scan(&peers); err != nil || peers != 0 {
		t.Fatalf("AWG access check affected legacy reservations: count=%d, error=%v", peers, err)
	}
}
