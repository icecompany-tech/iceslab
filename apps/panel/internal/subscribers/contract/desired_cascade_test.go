package contract_test

import (
	"context"
	"net/url"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// A candidate for the cascade worker must never reach the immediate add path.
// Exercise both discovery and single-node reconciliation against the same snapshot.
func TestCascadeMembershipScope(t *testing.T) {
	dsn := os.Getenv("ADMISSIONS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a dedicated, empty loopback admissions database")
	}
	targetURL, err := url.Parse(dsn)
	if err != nil || targetURL.Hostname() != "127.0.0.1" || targetURL.Path != "/iceslab_admissions_test" {
		t.Fatal("expected dedicated admissions database")
	}
	ctx := t.Context()
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("connect to admissions test database")
	}
	defer func() { _ = db.Close(context.Background()) }()
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var empty bool
	if err := tx.QueryRow(ctx, "select current_database()='iceslab_admissions_test' and not exists(select from nodes) and not exists(select from users)").Scan(&empty); err != nil || !empty {
		t.Fatal("expected empty synthetic database")
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Now().UTC().Truncate(time.Millisecond)
	node, exit, group, user, xrayID := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	cascade, entry, direction := uuid.New(), uuid.New(), uuid.New()
	exec("insert into nodes(id,name,address,status,heartbeat_secret,updated_at) values($1,'entry','192.0.2.10','unreachable','fixture',now()),($2,'exit','192.0.2.11','online','fixture',now())", node, exit)
	exec("insert into groups(id,name,updated_at) values($1,'test',now())", group)
	exec("insert into users(id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at) values($1,'test','test','synthetic','hy','private','pk','nv',$2,now())", user, xrayID)
	const peerKey = "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE="
	exec("update users set amneziawg_public_key=$2 where id=$1", user, peerKey)
	exec("insert into group_members(group_id,user_id) values($1,$2)", group, user)
	addBinding := func(n uuid.UUID, name, protocol, transport string, port int, gen *int16) (uuid.UUID, uuid.UUID) {
		t.Helper()
		p, b := uuid.New(), uuid.New()
		exec("insert into profiles(id,name,protocol,config,awg_protocol) values($1,$2,$3,'{}',$4)", p, name, protocol, gen)
		exec("insert into profile_node_bindings(id,profile_id,node_id,port,transport) values($1,$2,$3,$4,$5)", b, p, n, port, transport)
		exec("insert into hosts(id,binding_id,updated_at) values($1,$2,now())", uuid.New(), b)
		exec("insert into group_profiles(group_id,profile_id) values($1,$2)", group, p)
		return p, b
	}
	xrayP, xrayB := addBinding(node, "direct", "xray", "tcp", 443, nil)
	_, exitB := addBinding(exit, "neighbour", "xray", "tcp", 443, nil)
	exec("insert into cascades(id,name,enabled,updated_at) values($1,'cascade',true,now())", cascade)
	exec("insert into cascade_positions(id,cascade_id,position,entry_protocol) values($1,$2,0,'xray')", entry, cascade)
	exec("insert into cascade_position_nodes(position_id,node_id) values($1,$2)", entry, node)
	exec("insert into cascade_directions(id,cascade_id,tag,country_code) values($1,$2,1,'NL')", direction, cascade)
	exec("insert into cascade_direction_nodes(direction_id,node_id) values($1,$2)", direction, exit)

	check := func(n uuid.UUID, action subscribers.MembershipAction, policy bool, ids ...uuid.UUID) *wire.AddUserRequest {
		t.Helper()
		one, err := subscribers.DesiredNodeMembership(ctx, tx, user, n, at)
		if err != nil {
			t.Fatal(err)
		}
		all, err := subscribers.DesiredMembership(ctx, tx, user, at)
		if err != nil {
			t.Fatal(err)
		}
		index := slices.IndexFunc(all, func(target subscribers.MembershipTarget) bool { return target.NodeID == n })
		if one == nil || one.Action != action || index < 0 || !reflect.DeepEqual(*one, all[index]) {
			t.Fatalf("unexpected membership action for %s, wanted %s", n, action)
		}
		wanted, other := one.Add, one.CascadeAdd
		if policy {
			wanted, other = one.CascadeAdd, one.Add
		}
		if other != nil {
			t.Fatal("request available through wrong delivery path")
		}
		if len(ids) == 0 {
			if wanted != nil {
				t.Fatal("an empty scope must produce remove")
			}
			return nil
		}
		want := make([]string, len(ids))
		for i, b := range ids {
			want[i] = b.String()
		}
		slices.Sort(want)
		if wanted == nil || wanted.UserID != user.String() || wanted.Credentials.XrayUUID != xrayID.String() || wanted.InboundIDs == nil || !slices.Equal(*wanted.InboundIDs, want) {
			t.Fatal("incorrect or unrestricted candidate")
		}
		return wanted
	}

	check(node, subscribers.MembershipWaitFirstPush, false)
	exec("update nodes set last_inbound_sync_at=now()")
	check(node, subscribers.MembershipNeedsCascadePush, true, xrayB)
	check(exit, subscribers.MembershipAdd, false, exitB)
	gen := int16(3)
	awgP, awgB := addBinding(node, "awg", "amneziawg", "udp", 5001, &gen)
	exec(`update profiles set config='{"subnet":"10.66.0.0/24"}' where id=$1`, awgP)
	pending := check(node, subscribers.MembershipNeedsAWG, true, xrayB)
	if pending.Credentials.AmneziaWGAllowedIP3 != "" {
		t.Fatal("unallocated address in partial candidate")
	}
	exec("delete from group_profiles where group_id=$1 and profile_id=$2", group, xrayP)
	check(node, subscribers.MembershipNeedsAWG, true)
	exec("insert into amneziawg_peers(id,profile_id,user_id,ip) values($1,$2,$3,'10.66.0.2')", uuid.New(), awgP, user)
	ready := check(node, subscribers.MembershipNeedsCascadePush, true, awgB)
	target, err := subscribers.DesiredNodeMembership(ctx, tx, user, node, at)
	req := subscribers.AWGPeerRequest{ProfileID: awgP, Subnet: "10.66.0.0/24"}
	if err != nil || target.Add != nil || !target.HasAWGPeer(req) {
		t.Fatal("prepared cascade scope lost its allocated profile")
	}
	if ready.Credentials.AmneziaWGPublicKey != peerKey || ready.Credentials.AmneziaWGAllowedIP3 != "10.66.0.2" || ready.Credentials.AmneziaWGAllowedIP != "" {
		t.Fatal("wrong AWG generation or peer")
	}
	exec("insert into group_profiles(group_id,profile_id) values($1,$2)", group, xrayP)
	check(node, subscribers.MembershipNeedsCascadePush, true, xrayB, awgB)
	exec("update users set expire_at=$2 where id=$1", user, at)
	check(node, subscribers.MembershipRemove, false)
	exec("update users set expire_at=null where id=$1", user)

	// On a chain-only entry, switching a cascade off removes that protocol's
	// grant but must retain the independent Xray grant on the same node.
	exec("update cascade_positions set entry_protocol='amneziawg' where id=$1", entry)
	exec("insert into group_cascades_off(group_id,cascade_id) values($1,$2)", group, cascade)
	bare := check(node, subscribers.MembershipNeedsCascadePush, true, xrayB)
	if bare.Credentials.AmneziaWGAllowedIP3 != "" {
		t.Fatal("revoked chain-only AWG peer in candidate")
	}
	exec("delete from group_profiles where group_id=$1 and profile_id=$2", group, xrayP)
	check(node, subscribers.MembershipRemove, false)
	check(exit, subscribers.MembershipAdd, false, exitB)

	// Pre-topology hop cascades have no per-user entry policy in Fastify.
	// Their scoped membership still uses the existing direct path.
	exec("delete from cascade_positions where id=$1", entry)
	exec("insert into cascade_hops(id,cascade_id,node_id,position,entry_protocol) values($1,$2,$3,0,'xray'),($4,$2,$5,1,null)", uuid.New(), cascade, node, uuid.New(), exit)
	check(node, subscribers.MembershipAdd, false, awgB)
}
