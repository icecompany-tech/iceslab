package contract

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// Exercise the real squad ACL and route-policy readers in the fixture's
// transaction. Nothing from this check is used as an issued credential.
// The transaction is rolled back before the ordinary snapshot checks.
func checkNoAdsSquad(t *testing.T, tx pgx.Tx, asOf time.Time, node, cascade, policy, base, special uuid.UUID, groups, users []uuid.UUID) {
	t.Helper()
	ctx := t.Context()
	change := func(rows int64, q string, args ...any) {
		t.Helper()
		tag, err := tx.Exec(ctx, q, args...)
		if err != nil || tag.RowsAffected() != rows {
			t.Fatalf("squad setup or grant change failed: %v", err)
		}
	}
	a, b := users[3], users[0]
	change(2, "DELETE FROM group_profiles WHERE group_id=ANY($1)", groups[1:3])
	change(1, "UPDATE cascades SET auto_profile=false WHERE id=$1", cascade)
	change(1, "DELETE FROM node_policy_rules WHERE policy_id=$1", policy)
	for i, r := range []struct {
		domains []string
		dir     uuid.UUID
	}{
		{[]string{"domain:google.test", "domain:youtube.test", "domain:gstatic.test"}, special},
		{[]string{"domain:test"}, base},
	} {
		change(1, "INSERT INTO node_policy_rules(id,policy_id,position,match_domain,action_kind,action_direction_id,updated_at) VALUES($1,$2,$3,$4,'cascade',$5,now())", uuid.New(), policy, i, r.domains, r.dir)
	}
	route := uuid.New()
	change(1, "INSERT INTO route_policies(id,name,ordinal,direct_domains,block_domains,updated_at) VALUES($1,$2,23,ARRAY['domain:google.test'],ARRAY['domain:blocked.google.test'],now())", route, route.String())
	grant := func() {
		change(1, "INSERT INTO group_route_policies(group_id,policy_id) VALUES($1,$2)", groups[3], route)
	}
	read := func(direct bool) *wire.EntryDrawing {
		t.Helper()
		d, err := NewEntryDrawings(tx).Of(ctx, node, asOf)
		if err != nil || d == nil || d.Mode != "legacy" || d.BaseDigest == "" {
			t.Fatalf("squad drawing unavailable: %v", err)
		}
		var p wire.NodePolicy
		both := []string{a.String(), b.String()}
		slices.Sort(both)
		if json.Unmarshal(d.Policy, &p) != nil || len(p.Rules) != 2 || p.Rules[0].Action.Exit != "cascade-link-out-d2-0" || !slices.Equal(p.Rules[0].Action.Users, []string{a.String()}) || p.Rules[1].Action.Exit != "cascade-link-out-d1-0" || !slices.Equal(p.Rules[1].Action.Users, both) {
			t.Fatal("unexpected No Ads or ordinary audience")
		}
		var rules []struct {
			VlessRoute, OutboundTag string
			User, Domain            []string
		}
		if json.Unmarshal(d.RoutingRules, &rules) != nil || len(rules) < 3 {
			t.Fatal("missing entry rules")
		}
		trap := rules[len(rules)-1]
		tags := []string{strconv.Itoa(23*256 + 1), strconv.Itoa(23*256 + 2)}
		if trap.OutboundTag != "blocked" || len(trap.User) != 0 || len(trap.Domain) != 0 || slices.Contains(strings.Split(trap.VlessRoute, ","), strconv.Itoa(65535-23)) {
			t.Fatal("invalid final trap or unexpected Auto")
		}
		for i, tag := range tags {
			if !slices.Contains(strings.Split(trap.VlessRoute, ","), tag) {
				t.Fatal("tag missing from final trap")
			}
			var order []string
			for _, r := range rules[:len(rules)-1] {
				routes := strings.Split(r.VlessRoute, ",")
				if r.OutboundTag == "direct" && (!direct || !slices.Equal(routes, tags) || !slices.Equal(r.Domain, []string{"domain:google.test"})) {
					t.Fatal("wide or unexpected Direct exception")
				}
				if !slices.Contains(routes, tag) {
					continue
				}
				if !slices.Equal(r.User, []string{a.String()}) {
					t.Fatal("foreign route grant")
				}
				if r.OutboundTag == "blocked" && !slices.Equal(r.Domain, []string{"domain:blocked.google.test"}) {
					t.Fatal("incorrect block domain")
				}
				order = append(order, r.OutboundTag)
			}
			if direct && !slices.Equal(order, []string{"blocked", "direct", fmt.Sprintf("cascade-link-out-d%d-0", i+1)}) || !direct && len(order) != 0 {
				t.Fatal("variant order or audience lost")
			}
		}
		return d
	}
	grant()
	before := read(true)
	change(1, "DELETE FROM group_route_policies WHERE group_id=$1 AND policy_id=$2", groups[3], route)
	after := read(false)
	grant()
	again := read(true)
	if before.BaseDigest != after.BaseDigest || !bytes.Equal(before.Policy, after.Policy) || !bytes.Equal(before.RoutingRules, again.RoutingRules) || bytes.Equal(before.RoutingRules, after.RoutingRules) {
		t.Fatal("unrelated routing change or nonrepeatable grant")
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal("squad rollback")
	}
	fmt.Println("SQUAD_CHECKED")
}
