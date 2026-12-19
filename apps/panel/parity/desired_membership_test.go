package parity_test

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	s "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

// The fixture lives in one transaction and is rolled back in full.
func TestDesiredNodeMembership(t *testing.T) {
	db, _ := admissionsTestDB(t)
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	at := time.Now().UTC().Truncate(time.Millisecond)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	n, other, g, u, p, b, h := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	secretID := uuid.New()
	exec("INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,'n','192.0.2.10','unreachable','test',now()),($2,'o','192.0.2.11','online','test',now())", n, other)
	exec("INSERT INTO groups(id,name,updated_at) VALUES($1,'g',now())", g)
	exec("INSERT INTO users(id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at) VALUES($1,'test','test','synthetic','hy','private','pk','nv',$2,now())", u, secretID)
	exec("INSERT INTO profiles(id,name,protocol,config) VALUES($1,'x','xray','{}')", p)
	exec("INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,443,'tcp')", b, p, n)
	exec("INSERT INTO hosts(id,binding_id,updated_at) VALUES($1,$2,now())", h, b)
	exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", g, p)
	exec("INSERT INTO group_members(group_id,user_id) VALUES($1,$2)", g, u)
	check := func(node uuid.UUID, action s.MembershipAction, ids ...uuid.UUID) *s.MembershipTarget {
		t.Helper()
		target, err := s.DesiredNodeMembership(ctx, tx, u, node, at)
		if err != nil {
			t.Fatal(err)
		}
		all, err := s.DesiredMembership(ctx, tx, u, at)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(all, func(t s.MembershipTarget) bool { return t.NodeID == node })
		if action == "" {
			if i >= 0 || target != nil {
				t.Fatal("excluded node returned")
			}
			return nil
		}
		if target == nil || target.Action != action || i < 0 || !reflect.DeepEqual(all[i], *target) {
			t.Fatalf("incorrect child action, expected %s", action)
		}
		if len(ids) == 0 {
			if action == s.MembershipAdd || target.Add != nil {
				t.Fatal("expected a remove command without a grant payload")
			}
			return target
		}
		want := make([]string, len(ids))
		for i, id := range ids {
			want[i] = id.String()
		}
		slices.Sort(want)
		if target.Add == nil || target.Add.UserID != u.String() || target.Add.InboundIDs == nil || len(want) == 0 || !slices.Equal(*target.Add.InboundIDs, want) {
			t.Fatal("missing or too broad user scope")
		}
		return target
	}
	check(n, s.MembershipWaitFirstPush)
	check(other, s.MembershipRemove)
	exec("UPDATE nodes SET last_inbound_sync_at=now() WHERE id=$1", n)
	direct := check(n, s.MembershipAdd, b).Add
	c := direct.Credentials
	if c.XrayUUID != secretID.String() || c.TuicUUID != secretID.String() || c.HysteriaPassword != "hy" || c.NaivePassword != "nv" || c.AmneziaWGPublicKey != "pk" || c.TuicPassword == "" || c.AnytlsPassword == c.ShadowtlsPassword {
		t.Fatal("incomplete protocol credentials")
	}
	exec("DELETE FROM group_members WHERE group_id=$1 AND user_id=$2", g, u)
	check(n, s.MembershipRemove)
	exec("INSERT INTO group_members(group_id,user_id) VALUES($1,$2)", g, u)
	check(n, s.MembershipAdd, b)
	exec("UPDATE users SET expire_at=$2 WHERE id=$1", u, at)
	check(n, s.MembershipRemove)
	exec("UPDATE users SET expire_at=$2 WHERE id=$1", u, at.Add(time.Millisecond))
	check(n, s.MembershipAdd, b)
	exec("UPDATE users SET status='disabled' WHERE id=$1", u)
	check(n, s.MembershipRemove)
	exec("UPDATE users SET status='active',deleted_at=now() WHERE id=$1", u)
	check(n, s.MembershipRemove)
	exec("UPDATE users SET deleted_at=null,expire_at=null WHERE id=$1", u)
	// Before replacing the old squad, it grants both a retained and a retired
	// direct Xray binding. A separate squad serves only the neighbouring node.
	old, neighbour := uuid.New(), uuid.New()
	exec("INSERT INTO groups(id,name,updated_at) VALUES($1,'old',now()),($2,'neighbour',now())", old, neighbour)
	insertDirect := func(node, group uuid.UUID, name string, port int) uuid.UUID {
		t.Helper()
		profile, binding := uuid.New(), uuid.New()
		exec("INSERT INTO profiles(id,name,protocol,config) VALUES($1,$2,'xray','{}')", profile, name)
		exec("INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,$4,'tcp')", binding, profile, node, port)
		exec("INSERT INTO hosts(id,binding_id,updated_at) VALUES($1,$2,now())", uuid.New(), binding)
		exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", group, profile)
		return binding
	}
	retired := insertDirect(n, old, "retired", 444)
	otherID := insertDirect(other, neighbour, "neighbour", 443)
	exec("UPDATE nodes SET last_inbound_sync_at=now() WHERE id=$1", other)
	exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", old, p)
	exec("INSERT INTO group_members(group_id,user_id) VALUES($1,$3),($2,$3)", old, neighbour, u)
	exec("DELETE FROM group_members WHERE group_id=$1 AND user_id=$2", g, u)
	check(n, s.MembershipAdd, b, retired)
	check(other, s.MembershipAdd, otherID)

	// The replacement squad also grants b. Only unambiguous, addressed AWG
	// generations may join the interim scope; the lower 1.x port is shadowed.
	awg := func(name string, gen, port int) (uuid.UUID, uuid.UUID) {
		t.Helper()
		profile, binding := uuid.New(), uuid.New()
		exec("INSERT INTO profiles(id,name,protocol,config,awg_protocol) VALUES($1,$2,'amneziawg','{}',$3)", profile, name, gen)
		exec("INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,$4,'udp')", binding, profile, n, port)
		exec("INSERT INTO hosts(id,binding_id,updated_at) VALUES($1,$2,now())", uuid.New(), binding)
		exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", g, profile)
		return profile, binding
	}
	pLow, _ := awg("low", 1, 5000)
	p1, b1 := awg("one", 1, 5001)
	p3, b3 := awg("three", 3, 5002)
	exec(`UPDATE profiles SET config='{"subnet":"10.66.0.0/24"}' WHERE id IN ($1,$2)`, pLow, p1)
	exec(`UPDATE profiles SET config='{"subnet":"10.67.0.0/24"}' WHERE id=$1`, p3)
	const peerKey = "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE="
	exec("UPDATE users SET amneziawg_public_key=$2 WHERE id=$1", u, peerKey)
	exec("INSERT INTO group_members(group_id,user_id) VALUES($1,$2)", g, u)
	wantPeers := func(target *s.MembershipTarget, want ...s.AWGPeerRequest) {
		t.Helper()
		if !slices.Equal(target.AWGRequests, want) {
			t.Fatal("allocation requests differ from the granted and served profiles")
		}
	}
	req1 := s.AWGPeerRequest{ProfileID: p1, Subnet: "10.66.0.0/24"}
	req3 := s.AWGPeerRequest{ProfileID: p3, Subnet: "10.67.0.0/24"}
	pending := check(n, s.MembershipNeedsAWG, b, retired)
	wantPeers(pending, req1, req3)
	if pending.HasAWGPeer(req1) || pending.HasAWGPeer(req3) {
		t.Fatal("unallocated peer was confirmed")
	}
	wantPeers(check(other, s.MembershipAdd, otherID))
	// Only the allocator supplies the default. A null binding override
	// removes the effective subnet despite the profile having a valid one.
	exec(`UPDATE profile_node_bindings SET overrides='{"subnet":null}' WHERE id=$1`, b1)
	wantPeers(check(n, s.MembershipNeedsAWG, b, retired), req3)
	exec(`UPDATE profile_node_bindings SET overrides='{"subnet":"10.66.66.0/24"}' WHERE id=$1`, b1)
	wantPeers(check(n, s.MembershipNeedsAWG, b, retired), req3)
	exec(`UPDATE profiles SET config='{}' WHERE id=$1`, p1)
	wantPeers(check(n, s.MembershipNeedsAWG, b, retired), s.AWGPeerRequest{ProfileID: p1, Subnet: "10.66.66.0/24"}, req3)
	exec(`UPDATE profile_node_bindings SET overrides='{}' WHERE id=$1`, b1)
	wantPeers(check(n, s.MembershipNeedsAWG, b, retired), req3)
	exec(`UPDATE profiles SET config='{"subnet":"10.66.0.0/24"}' WHERE id=$1`, p1)
	exec("UPDATE users SET expire_at=$2 WHERE id=$1", u, at)
	wantPeers(check(n, s.MembershipRemove))
	exec("UPDATE users SET expire_at=null WHERE id=$1", u)
	exec("DELETE FROM group_members WHERE group_id=$1 AND user_id=$2", old, u)
	scoped := check(n, s.MembershipNeedsAWG, b).Add
	if scoped.Credentials.AmneziaWGAllowedIP != "" || scoped.Credentials.AmneziaWGAllowedIP3 != "" {
		t.Fatal("unallocated generation included a peer")
	}
	check(other, s.MembershipAdd, otherID)
	// With no independent direct grant, a waiting AWG generation means remove.
	exec("DELETE FROM group_profiles WHERE group_id=$1 AND profile_id=$2", g, p)
	check(n, s.MembershipNeedsAWG)
	exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", g, p)
	// Pending first push has no known accepted binding IDs on the target node.
	exec("UPDATE nodes SET last_inbound_sync_at=null WHERE id=$1", n)
	wantPeers(check(n, s.MembershipWaitFirstPush))
	wantPeers(check(other, s.MembershipAdd, otherID))
	exec("UPDATE nodes SET last_inbound_sync_at=now() WHERE id=$1", n)
	exec("INSERT INTO amneziawg_peers(id,profile_id,user_id,ip) VALUES($1,$2,$3,'10.66.0.2')", uuid.New(), p1, u)
	part := check(n, s.MembershipNeedsAWG, b, b1)
	wantPeers(part, req3)
	if !part.HasAWGPeer(req1) || part.HasAWGPeer(req3) || part.HasAWGPeer(s.AWGPeerRequest{ProfileID: p1, Subnet: req3.Subnet}) {
		t.Fatal("post-allocation check crossed profile or pool boundaries")
	}
	one := part.Add
	if one.Credentials.AmneziaWGAllowedIP != "10.66.0.2" || one.Credentials.AmneziaWGAllowedIP3 != "" {
		t.Fatal("partial allocation did not isolate generations")
	}
	exec("INSERT INTO amneziawg_peers(id,profile_id,user_id,ip) VALUES($1,$2,$3,'10.67.0.2')", uuid.New(), p3, u)
	check(n, s.MembershipNeedsAWG, b, b1, b3)
	exec("DELETE FROM group_profiles WHERE group_id=$1 AND profile_id=$2", g, pLow)
	exec("UPDATE amneziawg_peers SET ip='10.67.0.1' WHERE profile_id=$1 AND user_id=$2", p3, u)
	wantPeers(check(n, s.MembershipNeedsAWG, b, b1))
	exec("UPDATE amneziawg_peers SET ip='10.67.0.2' WHERE profile_id=$1 AND user_id=$2", p3, u)
	ready := check(n, s.MembershipAdd, b, b1, b3)
	wantPeers(ready)
	if !ready.HasAWGPeer(req1) || !ready.HasAWGPeer(req3) {
		t.Fatal("missing served peer after allocation")
	}
	full := ready.Add
	if full.Credentials.AmneziaWGAllowedIP != "10.66.0.2" || full.Credentials.AmneziaWGAllowedIP3 != "10.67.0.2" {
		t.Fatal("AWG generation mixup")
	}
	exec("INSERT INTO group_hosts(group_id,host_id) VALUES($1,$2)", g, h)
	restricted := check(n, s.MembershipAdd, b)
	wantPeers(restricted)
	if restricted.HasAWGPeer(req1) || restricted.HasAWGPeer(req3) {
		t.Fatal("stored peers survived the narrower host grant")
	}
	exec("DELETE FROM amneziawg_peers WHERE user_id=$1", u)
	wantPeers(check(n, s.MembershipAdd, b))
	narrow := restricted.Add
	if narrow.Credentials.AmneziaWGAllowedIP != "" || narrow.Credentials.AmneziaWGAllowedIP3 != "" {
		t.Fatal("narrowed scope retained AWG address")
	}
	cascade, pos := uuid.New(), uuid.New()
	exec("INSERT INTO cascades(id,name,enabled,updated_at) VALUES($1,'c',true,now())", cascade)
	exec("INSERT INTO cascade_positions(id,cascade_id,position,entry_protocol) VALUES($1,$2,0,'xray')", pos, cascade)
	exec("INSERT INTO cascade_position_nodes(position_id,node_id) VALUES($1,$2)", pos, n)
	// Removing the old squad while the new one still reaches this cascade
	// cannot leave the old grants applied while waiting for the full push.
	exec("INSERT INTO group_members(group_id,user_id) VALUES($1,$2)", old, u)
	check(n, s.MembershipNeedsCascadePush)
	exec("DELETE FROM group_members WHERE group_id=$1 AND user_id=$2", old, u)
	check(n, s.MembershipNeedsCascadePush)
	check(other, s.MembershipAdd, otherID)
	exec("DELETE FROM group_members WHERE group_id=$1 AND user_id=$2", g, u)
	check(n, s.MembershipRemove)
	exec("UPDATE nodes SET status='disabled' WHERE id=$1", n)
	check(n, "")
	ids, err := fleet.NewNodes(tx).MembershipNodeIDs(ctx)
	if err != nil || !slices.Equal(ids, []uuid.UUID{other}) {
		t.Fatal("wrong queue discovery targets")
	}
	exec("UPDATE nodes SET deleted_at=now() WHERE id=$1", other)
	check(other, "")
}
