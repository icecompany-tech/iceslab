package contract_test

import (
	"context"
	"encoding/base64"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

func TestAWGPeerFinalAuthorizationSnapshot(t *testing.T) {
	db := awgTestPool(t)
	ctx := t.Context()
	node, otherNode := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{node, otherNode} {
		awgExec(t, db, `INSERT INTO nodes(id,name,address,status,heartbeat_secret,last_inbound_sync_at,updated_at)
			VALUES($1,$2,$3,'online','fixture',now(),now())`, id, id.String(), "node-"+id.String()+".invalid")
		awgCleanup(t, db, "DELETE FROM nodes WHERE id=$1", id)
	}
	profile := awgProfile(t, db, `{"subnet":"10.128.0.0/29"}`)
	shadowProfile := awgProfile(t, db, `{"subnet":"10.129.0.0/29"}`)
	user := awgPerson(t, db)
	validKey := base64.StdEncoding.EncodeToString(make([]byte, 32))
	awgExec(t, db, "UPDATE users SET amneziawg_public_key=$2 WHERE id=$1", user, validKey)
	binding, shadow, host, otherHost := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	awgExec(t, db, `INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport)
		VALUES($1,$2,$3,5000,'udp'),($4,$5,$3,4999,'udp')`, binding, profile, node, shadow, shadowProfile)
	awgExec(t, db, "INSERT INTO hosts(id,binding_id,updated_at) VALUES($1,$2,now()),($3,$4,now())", host, binding, otherHost, shadow)
	squad, hostOnly := uuid.New(), uuid.New()
	for _, g := range []uuid.UUID{squad, hostOnly} {
		awgExec(t, db, "INSERT INTO groups(id,name,updated_at) VALUES($1,$2,now())", g, g.String())
		awgCleanup(t, db, "DELETE FROM groups WHERE id=$1", g)
		awgExec(t, db, "INSERT INTO group_members(group_id,user_id) VALUES($1,$2)", g, user)
	}
	awgExec(t, db, "INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", squad, profile)
	awgExec(t, db, "INSERT INTO group_hosts(group_id,host_id) VALUES($1,$2),($3,$2)", squad, host, hostOnly)
	request := []subscribers.AWGPeerRequest{awgRequest(profile, "10.128.0.0/29")}

	check := func(tx pgx.Tx, want bool) {
		t.Helper()
		got, err := subscribers.CanCommitAWGPeer(ctx, tx, user, node, profile)
		if err != nil || got != want {
			t.Fatalf("final peer grant = %t, want %t: %v", got, want, err)
		}
	}
	begin := func() pgx.Tx {
		t.Helper()
		tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	checkCurrent := func(want bool) {
		t.Helper()
		tx := begin()
		check(tx, want)
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	reserve := func(tx pgx.Tx) {
		t.Helper()
		reserve, err := subscribers.AllocateAWGPeers(ctx, tx, user, request)
		if err != nil {
			t.Fatal(err)
		}
		checkAWG(t, reserve[profile], subscribers.AWGPeerReady, "10.128.0.2")
	}

	// Change the authorized host in a separate committed transaction after
	// the worker's preliminary insert. Host access in another squad is
	// insufficient unless that same squad also grants the profile.
	tx := begin()
	reserve(tx)
	check(tx, true)
	awgExec(t, db, "UPDATE group_hosts SET host_id=$3 WHERE group_id=$1 AND host_id=$2", squad, host, otherHost)
	check(tx, false)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var noPeer bool
	if err := db.QueryRow(ctx, "SELECT NOT EXISTS (SELECT FROM amneziawg_peers WHERE user_id=$1 AND profile_id=$2)", user, profile).Scan(&noPeer); err != nil || !noPeer {
		t.Fatalf("the provisional reservation survived a rolled-back grant: %v", err)
	}
	awgExec(t, db, "UPDATE group_hosts SET host_id=$3 WHERE group_id=$1 AND host_id=$2", squad, otherHost, host)

	// The transaction's start time itself still predates expiry. Only a fresh
	// statement clock can reject at the end of this transaction.
	expires := begin()
	reserve(expires)
	check(expires, true)
	awgExec(t, db, "UPDATE users SET expire_at=clock_timestamp() WHERE id=$1", user)
	var sinceStart bool
	if err := expires.QueryRow(ctx, "SELECT expire_at > transaction_timestamp() FROM users WHERE id=$1", user).Scan(&sinceStart); err != nil || !sinceStart {
		t.Fatalf("transaction-time control did not precede expiry: %v", err)
	}
	check(expires, false)
	if err := expires.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	awgExec(t, db, "UPDATE users SET expire_at=NULL WHERE id=$1", user)
	committed := begin()
	reserve(committed)
	check(committed, true)
	if err := committed.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	awgExec(t, db, "UPDATE hosts SET enabled=false WHERE id=$1", host)
	checkCurrent(false)
	awgExec(t, db, "UPDATE hosts SET enabled=true WHERE id=$1", host)
	awgExec(t, db, "UPDATE nodes SET last_inbound_sync_at=NULL WHERE id=$1", node)
	checkCurrent(false)
	awgExec(t, db, "UPDATE nodes SET last_inbound_sync_at=now() WHERE id=$1", node)
	awgExec(t, db, "UPDATE profile_node_bindings SET port=5001 WHERE id=$1", shadow)
	checkCurrent(false)
	awgExec(t, db, "UPDATE profile_node_bindings SET port=5000, transport='tcp' WHERE id=$1", shadow)
	checkCurrent(false)
	awgExec(t, db, "UPDATE profile_node_bindings SET port=4999 WHERE id=$1", shadow)
	checkCurrent(true)
	awgExec(t, db, "UPDATE profile_node_bindings SET enabled=false WHERE id=$1", binding)
	checkCurrent(false)
	awgExec(t, db, "UPDATE profile_node_bindings SET enabled=true WHERE id=$1", binding)
	awgExec(t, db, `UPDATE profile_node_bindings SET overrides='{"subnet":"10.128.0.1/29"}' WHERE id=$1`, binding)
	checkCurrent(false) // The selected inbound now treats the peer as its gateway.
	awgExec(t, db, "UPDATE profile_node_bindings SET overrides=NULL WHERE id=$1", binding)

	cascade, older, pos, dir := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	awgExec(t, db, `INSERT INTO cascades(id,name,created_at,updated_at)
		VALUES($1,$2,now(),now()),($3,$4,now()-interval '1 hour',now())`, cascade, cascade.String(), older, older.String())
	awgCleanup(t, db, "DELETE FROM cascades WHERE id=$1", cascade)
	awgCleanup(t, db, "DELETE FROM cascades WHERE id=$1", older)
	awgExec(t, db, "INSERT INTO cascade_positions(id,cascade_id,position,entry_protocol) VALUES($1,$2,0,'amneziawg')", pos, cascade)
	awgExec(t, db, "INSERT INTO cascade_position_nodes(position_id,node_id) VALUES($1,$2)", pos, node)
	awgExec(t, db, "INSERT INTO cascade_directions(id,cascade_id,tag) VALUES($1,$2,1)", dir, cascade)
	awgExec(t, db, "INSERT INTO cascade_direction_nodes(direction_id,node_id) VALUES($1,$2)", dir, otherNode)
	awgExec(t, db, "INSERT INTO group_cascades_off(group_id,cascade_id) VALUES($1,$2)", squad, cascade)
	checkCurrent(false)
	awgExec(t, db, "INSERT INTO cascade_hops(id,cascade_id,node_id,position) VALUES($1,$2,$3,0)", uuid.New(), older, otherNode)
	checkCurrent(true) // An overlap away from the entry still kills the whole younger cascade.
	awgExec(t, db, "UPDATE cascades SET enabled=false WHERE id=$1", older)
	checkCurrent(false)
	awgExec(t, db, "UPDATE cascades SET enabled=false WHERE id=$1", cascade)
	checkCurrent(true)
	awgExec(t, db, "UPDATE users SET deleted_at=now() WHERE id=$1", user)
	checkCurrent(false)
}
