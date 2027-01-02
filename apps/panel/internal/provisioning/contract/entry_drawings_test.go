package contract

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestEntryDrawingSharedSnapshot(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("PANEL_TEST_DATABASE_URL is required in CI")
		}
		t.Skip("PANEL_TEST_DATABASE_URL is not set")
	}
	ctx := t.Context()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	entry, left, right, cascade, pos := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	d1, d2, profile, binding, policy := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	nodeIDs := []uuid.UUID{entry, left, right}
	groups := []uuid.UUID{uuid.New(), uuid.New(), uuid.New(), uuid.New()}
	users := []uuid.UUID{uuid.New(), uuid.New(), uuid.New(), uuid.New()}
	exec := func(db interface {
		Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	}, query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		clean, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, item := range []struct {
			query string
			arg   any
		}{
			{"DELETE FROM users WHERE id=ANY($1)", users},
			{"DELETE FROM groups WHERE id=ANY($1)", groups},
			{"DELETE FROM node_policies WHERE id=$1", policy},
			{"DELETE FROM cascades WHERE id=$1", cascade},
			{"DELETE FROM profiles WHERE id=$1", profile},
			{"DELETE FROM nodes WHERE id=ANY($1)", nodeIDs},
		} {
			if _, err := db.Exec(clean, item.query, item.arg); err != nil {
				t.Errorf("cleanup entry fixture: %v", err)
			}
		}
	})
	for i, id := range nodeIDs {
		exec(db, "INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,$2,$3,'online','fixture',now())", id, id.String(), fmt.Sprintf("192.0.2.%d", 10+i))
	}
	exec(db, "UPDATE nodes SET last_inbound_sync_at=now(), desired_revision=4, applied_revision=4, chain_secret=$2 WHERE id=$1", entry, []byte("synthetic-chain-password"))
	exec(db, "INSERT INTO cascades(id,name,enabled,auto_profile,updated_at) VALUES($1,$2,true,true,now())", cascade, cascade.String())
	exec(db, "INSERT INTO cascade_positions(id,cascade_id,position,entry_protocol) VALUES($1,$2,0,'xray')", pos, cascade)
	exec(db, "INSERT INTO cascade_position_nodes(position_id,node_id) VALUES($1,$2)", pos, entry)
	for i, step := range []struct{ id, node uuid.UUID }{{d1, left}, {d2, right}} {
		tag := i + 1
		exec(db, "INSERT INTO cascade_directions(id,cascade_id,tag) VALUES($1,$2,$3)", step.id, cascade, tag)
		exec(db, "INSERT INTO cascade_direction_nodes(direction_id,node_id) VALUES($1,$2)", step.id, step.node)
		const cred = `{"protocol":"shadowsocks","port":24000,"psk":"synthetic-fixture","method":"aes-128-gcm"}`
		exec(db, "INSERT INTO cascade_links(id,cascade_id,from_node_id,to_node_id,direction_tag,protocol,config,port) VALUES($1,$2,$3,$4,$5,'shadowsocks',$6,24000)", uuid.New(), cascade, entry, step.node, tag, cred)
	}
	exec(db, "INSERT INTO node_policies(id,name,updated_at) VALUES($1,$2,now())", policy, policy.String())
	exec(db, "INSERT INTO node_policy_rules(id,policy_id,position,match_domain,action_kind,action_direction_id,updated_at) VALUES($1,$2,0,ARRAY['domain:synthetic.test'],'cascade',$3,now())", uuid.New(), policy, d1)
	exec(db, "UPDATE nodes SET policy_id=$2 WHERE id=$1", entry, policy)
	exec(db, "INSERT INTO profiles(id,name,protocol,config) VALUES($1,$2,'xray','{}')", profile, profile.String())
	exec(db, "INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,443,'tcp')", binding, profile, entry)
	exec(db, "INSERT INTO hosts(id,binding_id,updated_at) VALUES($1,$2,now())", uuid.New(), binding)
	for i, user := range users {
		text := user.String()
		group := groups[i]
		exec(db, "INSERT INTO groups(id,name,updated_at) VALUES($1,$2,now())", group, group.String())
		exec(db, `INSERT INTO users(id,short_id,username,status,subscription_token,hysteria_password,
			amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at)
			VALUES($1,$2,$3,'active',$3,'fixture','fixture','fixture','fixture',$4,now())`, user, text[:8], text, uuid.New())
		exec(db, "INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", group, profile)
		exec(db, "INSERT INTO group_members(group_id,user_id) VALUES($1,$2)", group, user)
	}
	for i, dir := range []uuid.UUID{d1, d2, d1} {
		exec(db, "INSERT INTO group_cascade_exits(group_id,cascade_id,direction_id) VALUES($1,$2,$3)", groups[i], cascade, dir)
	}

	exec(db, "INSERT INTO group_route_policies(group_id,policy_id) SELECT $1,id FROM route_policies WHERE ordinal=1", groups[2])

	begin := func(opts pgx.TxOptions) pgx.Tx {
		t.Helper()
		tx, err := db.BeginTx(ctx, opts)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	commit := func(tx pgx.Tx) {
		t.Helper()
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	asOf := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	read := func(tx pgx.Tx, node uuid.UUID) *wire.EntryDrawing {
		t.Helper()
		got, err := NewEntryDrawings(tx).Of(ctx, node, asOf)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	rr := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	fresh := func() *wire.EntryDrawing {
		t.Helper()
		tx := begin(rr)
		result := read(tx, entry)
		commit(tx)
		return result
	}
	if os.Getenv("ICESLAB_NO_ADS_SQUAD_LAB") == "1" {
		checkNoAdsSquad(t, begin(pgx.TxOptions{IsoLevel: pgx.RepeatableRead}), asOf, entry, cascade, policy, d1, d2, groups, users)
	}
	snapshot := begin(rr)
	initial := read(snapshot, entry)
	if initial == nil || initial.Mode != "legacy" || initial.BaseDigest == "" {
		t.Fatal("ready native legacy entry has no drawing")
	}
	if got := read(snapshot, left); got != nil {
		t.Fatal("exit received an entry drawing")
	}
	checkEntryDrawing(t, initial, users, []int{0, 2, 3}, []int{1, 3}, 3)
	checkEntryBase(t, snapshot, entry, initial, false)

	// Two editors have independent, uncommitted changes. The previously
	// opened read snapshot must retain all old rules even after both commits.
	a, b := begin(pgx.TxOptions{}), begin(pgx.TxOptions{})
	exec(a, "DELETE FROM group_cascade_exits WHERE group_id=$1", groups[0])
	exec(a, "INSERT INTO group_cascades_off(group_id,cascade_id) VALUES($1,$2)", groups[0], cascade)
	exec(b, "UPDATE group_cascade_exits SET direction_id=$1 WHERE group_id=$2", d1, groups[1])
	commit(a)
	checkEntryDrawing(t, fresh(), users, []int{2, 3}, []int{1, 3}, 3)
	commit(b)
	got := fresh()
	checkEntryDrawing(t, got, users, []int{1, 2, 3}, []int{3}, 3)
	if got.BaseDigest != initial.BaseDigest {
		t.Error("changing ACLs changed the independent base identity")
	}
	if old := read(snapshot, entry); !bytes.Equal(old.RoutingRules, initial.RoutingRules) || !bytes.Equal(old.Policy, initial.Policy) {
		t.Fatal("one read snapshot mixed rights from concurrent commits")
	}
	commit(snapshot)
	repeat := fresh()
	if !bytes.Equal(got.RoutingRules, repeat.RoutingRules) || !bytes.Equal(got.Policy, repeat.Policy) {
		t.Fatal("same source rendered different ACL bytes")
	}

	exec(db, "UPDATE nodes SET chain_sent_at=now(), chain_status='{\"running\":false}', chain_secret=$2 WHERE id=$1", entry, []byte("synthetic-chain-password"))
	if fresh() != nil {
		t.Error("a stopped handover was accepted as prepared")
	}
	exec(db, "UPDATE nodes SET chain_status='{\"running\":true}' WHERE id=$1", entry)
	handover := fresh()
	if handover == nil || handover.Mode != "handover" || handover.BaseDigest == initial.BaseDigest {
		t.Fatal("running handover has no independent base")
	}
	checkEntryDrawing(t, handover, users, []int{1, 2, 3}, []int{3}, 3)
	active := begin(rr)
	checkEntryBase(t, active, entry, handover, true)
	commit(active)
	exec(db, "UPDATE nodes SET desired_revision=applied_revision+1 WHERE id=$1", entry)
	if fresh() != nil {
		t.Error("pending config accepted as a prepared base")
	}
	exec(db, "UPDATE nodes SET desired_revision=applied_revision WHERE id=$1", entry)
	exec(db, "UPDATE users SET expire_at=$2 WHERE id=$1", users[2], asOf)
	expirySnapshot := begin(rr)
	checkEntryExpiry(t, expirySnapshot, entry, users[2], users[1], asOf)
	commit(expirySnapshot)

	// With no remaining roster, a prepared entry still needs a drawing: the
	// deny rules must replace the previous grants on the agent.
	exec(db, "DELETE FROM group_profiles WHERE group_id=ANY($1)", groups)
	empty := fresh()
	if empty == nil {
		t.Fatal("empty roster must render an explicit deny")
	}
	var closed []struct {
		Route string   `json:"vlessRoute"`
		To    string   `json:"outboundTag"`
		Users []string `json:"user"`
	}
	if err := json.Unmarshal(empty.RoutingRules, &closed); err != nil {
		t.Fatal(err)
	}
	var tagged int
	for _, rule := range closed {
		if rule.Route == "" {
			continue
		}
		tagged++
		if rule.To != "blocked" || rule.Users != nil {
			t.Error("an empty roster left an open route")
		}
	}
	var emptyPolicy wire.NodePolicy
	if err := json.Unmarshal(empty.Policy, &emptyPolicy); err != nil || len(emptyPolicy.Rules) != 0 || tagged != 1 {
		t.Errorf("empty roster did not close routes and policy together: %v", err)
	}

	exec(db, "UPDATE profiles SET engine='singbox' WHERE id=$1", profile)
	if fresh() != nil {
		t.Error("sing-box adapter with protocol=xray accepted as native Xray")
	}
}

// B's full-entry refresh must not restore A's expired rights while A's
// old account may still exist on the agent.
func checkEntryExpiry(t *testing.T, tx pgx.Tx, node, a, b uuid.UUID, expiry time.Time) {
	t.Helper()
	ctx := t.Context()
	for _, probe := range []struct {
		name string
		at   time.Time
		want bool
	}{
		{"before", expiry.Add(-time.Microsecond), true},
		{"equal", expiry, false},
		{"after", expiry.Add(time.Microsecond), false},
	} {
		target, err := subscribers.DesiredNodeMembership(ctx, tx, b, node, probe.at)
		if err != nil || target == nil || target.CascadeAdd == nil || target.CascadeAdd.UserID != b.String() {
			t.Fatalf("%s: B must independently qualify for entry delivery: %v", probe.name, err)
		}
		targetA, err := subscribers.DesiredNodeMembership(ctx, tx, a, node, probe.at)
		if err != nil || targetA == nil || (targetA.CascadeAdd != nil) != probe.want {
			t.Fatalf("%s: unexpected eligibility for A: %v", probe.name, err)
		}
		drawing, err := NewEntryDrawings(tx).Of(ctx, node, probe.at)
		if err != nil || drawing == nil {
			t.Fatalf("%s: B's drawing unavailable: %v", probe.name, err)
		}
		type entryRule struct {
			Tags  string   `json:"vlessRoute"`
			Users []string `json:"user"`
		}
		var rules []entryRule
		if err := json.Unmarshal(drawing.RoutingRules, &rules); err != nil {
			t.Fatal(err)
		}
		hasTag := func(user uuid.UUID, tag string) bool {
			return slices.ContainsFunc(rules, func(r entryRule) bool {
				return slices.Contains(strings.Split(r.Tags, ","), tag) && slices.Contains(r.Users, user.String())
			})
		}
		if hasTag(a, "1") != probe.want || hasTag(a, "257") != probe.want || !hasTag(b, "1") {
			t.Errorf("%s: direction/policy variant ACL diverges from subscriber eligibility", probe.name)
		}
		if policyHasUser(t, drawing.Policy, a) != probe.want || !policyHasUser(t, drawing.Policy, b) {
			t.Errorf("%s: top-level policy diverges from subscriber eligibility", probe.name)
		}
	}

	req, err := rendererFor(tx, nil).Request(ctx, node)
	if err != nil || req == nil {
		t.Fatalf("ordinary push failed: %v", err)
	}
	if !policyHasUser(t, req.Policy, a) {
		t.Error("ordinary push no longer retains Fastify's status-only policy")
	}
}

func policyHasUser(t *testing.T, raw json.RawMessage, user uuid.UUID) bool {
	t.Helper()
	var policy wire.NodePolicy
	if err := json.Unmarshal(raw, &policy); err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(policy.Rules, func(rule wire.NodePolicyRule) bool {
		return slices.Contains(rule.Action.Users, user.String())
	})
}

func checkEntryDrawing(t *testing.T, d *wire.EntryDrawing, users []uuid.UUID, a, b []int, auto int) {
	t.Helper()
	if d == nil {
		t.Fatal("drawing unavailable")
	}
	var rules []struct {
		Route    string   `json:"vlessRoute"`
		Outbound string   `json:"outboundTag"`
		Users    []string `json:"user"`
	}
	if err := json.Unmarshal(d.RoutingRules, &rules); err != nil || len(rules) == 0 {
		t.Fatalf("invalid routing rules: %v", err)
	}
	wantUsers := func(indices []int) []string {
		out := []string{}
		for _, i := range indices {
			out = append(out, users[i].String())
		}
		slices.Sort(out)
		return out
	}
	wants := map[string][]string{"1": wantUsers(a), "2": wantUsers(b), "257": wantUsers([]int{2}), "65535": wantUsers([]int{auto})}
	seen := map[string]bool{}
	for _, rule := range rules[:len(rules)-1] {
		for _, tag := range strings.Split(rule.Route, ",") {
			if want, relevant := wants[tag]; relevant {
				if !slices.Equal(rule.Users, want) {
					t.Errorf("tag %s allows %d users, want %d and exact IDs", tag, len(rule.Users), len(want))
				}
				seen[tag] = true
			} else if tag == "258" || tag == "65534" {
				t.Errorf("policy variant %s has a route for a user without that policy grant", tag)
			}
		}
	}
	tail := rules[len(rules)-1]
	denyTags := strings.Split(tail.Route, ",")
	if len(seen) != len(wants) || tail.Outbound != "blocked" || tail.Users != nil ||
		!slices.Contains(denyTags, "258") || !slices.Contains(denyTags, "65534") || !slices.Contains(denyTags, "65535") {
		t.Errorf("protected routes found %v; final route tags %q, outbound %q, scoped %t", seen, tail.Route, tail.Outbound, tail.Users != nil)
	}
	var policy wire.NodePolicy
	if err := json.Unmarshal(d.Policy, &policy); err != nil || len(policy.Rules) != 1 ||
		!slices.Equal(policy.Rules[0].Action.Users, wantUsers(a)) {
		t.Errorf("policy shortcut has different membership than the direction: %v", err)
	}
}

func checkEntryBase(t *testing.T, tx pgx.Tx, node uuid.UUID, drawing *wire.EntryDrawing, handover bool) {
	t.Helper()
	req, err := rendererFor(tx, nil).Request(t.Context(), node)
	if err != nil || req == nil {
		t.Fatalf("ordinary push render failed: %v", err)
	}
	var fragments json.RawMessage
	var chain *wire.NodeChain
	if handover {
		chain = req.Chain
		if chain == nil || chain.UserCore == nil {
			t.Fatal("ordinary push did not render handover")
		}
		fragments = chain.UserCore.Fragments
	} else {
		if req.Cascade == nil {
			t.Fatal("ordinary push did not render legacy")
		}
		fragments = req.Cascade.Fragments
	}
	base, err := wire.EntryBaseDigest(drawing.Mode, fragments, chain)
	if err != nil || base != drawing.BaseDigest {
		t.Fatalf("entry base differs from ordinary push: %v", err)
	}
	if _, err := wire.EntryDrawingDigest(*drawing); err != nil {
		t.Fatalf("entry payload is not wire ready: %v", err)
	}
}
