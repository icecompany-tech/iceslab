package cascades

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
)

func TestGREAdmissionChecksOwnershipOfBothEndpoints(t *testing.T) {
	pair := nodePair{from: uuid.New(), to: uuid.New()}
	for _, tc := range []struct {
		name               string
		owned, unavailable uuid.UUID
		code               string
		want               []uuid.UUID
	}{
		{"both free", uuid.Nil, uuid.Nil, "", []uuid.UUID{pair.from, pair.to}},
		{"entry owned", pair.from, uuid.Nil, "GRE_ENTRY_OWNED", []uuid.UUID{pair.from}},
		{"exit owned", pair.to, uuid.Nil, "GRE_ENTRY_OWNED", []uuid.UUID{pair.from, pair.to}},
		{"exit unavailable", uuid.Nil, pair.to, "GRE_ENTRY_OWNERSHIP_UNCONFIRMED", []uuid.UUID{pair.from, pair.to}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := &greOwnershipFixture{owned: tc.owned, unavailable: tc.unavailable}
			err := checkGREInboundOwnership(t.Context(), fixture, pair, map[string]any{})
			assertGREAdmissionCode(t, err, tc.code)
			if !slices.Equal(fixture.calls, tc.want) {
				t.Fatal("wrong ownership endpoints")
			}
		})
	}
}

type greOwnershipFixture struct {
	owned, unavailable uuid.UUID
	calls              []uuid.UUID
}

func (f *greOwnershipFixture) EntryRosterEpoch(_ context.Context, node uuid.UUID) (string, bool, error) {
	f.calls = append(f.calls, node)
	if node == f.unavailable {
		return "", false, errors.New("synthetic agent unavailable")
	}
	return "synthetic-epoch", node == f.owned, nil
}

func assertGREAdmissionCode(t *testing.T, err error, code string) {
	t.Helper()
	if code == "" {
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	var refusal *CapabilityError
	if !errors.As(err, &refusal) || refusal.Status != 409 || refusal.Body["error"] != code {
		t.Fatalf("expected GRE conflict %s, got %v", code, err)
	}
}

func TestGREAdmissionPolicyPostgres(t *testing.T) {
	db := newGREPostgresFixture(t)
	ctx := t.Context()
	_, err := db.Exec(ctx, `
CREATE TABLE cascade_positions (cascade_id uuid, link_params jsonb);
CREATE TABLE cascade_directions (cascade_id uuid, link_params jsonb);
`)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	q := sqlcgen.New(tx)
	pair := nodePair{from: uuid.New(), to: uuid.New()}
	policy, cascade, direction := uuid.New(), uuid.New(), uuid.New()
	scope := grePolicyScope{cascade: cascade, direction: direction, pair: pair}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(entry, code string) {
		t.Helper()
		scope.entryProtocol = entry
		assertGREAdmissionCode(t, checkGREPolicies(ctx, q, scope, map[string]any{}), code)
	}
	exec(`INSERT INTO nodes VALUES ($1, NULL), ($2, $3)`, pair.from, pair.to, policy)
	check("xray", "")
	check("hysteria", "")
	check("amneziawg", "GRE_TPROXY_UNSUPPORTED")
	// An unassigned catalog policy is allowed, including the default policy.
	exec(`INSERT INTO route_policies VALUES ($1, 'synthetic', 1, '{}', '{}')`, policy)
	check("xray", "")
	scope.entryPolicy = &policy
	check("xray", "GRE_POLICY_UNSUPPORTED")
	scope.entryPolicy = nil
	exec(`INSERT INTO node_policy_rules VALUES ($1, false, 'block'), ($1, true, 'cascade')`, policy)
	check("xray", "")
	exec(`INSERT INTO node_policy_rules VALUES ($1, true, 'block')`, policy)
	check("xray", "GRE_POLICY_UNSUPPORTED")
	exec(`DELETE FROM node_policy_rules`)
	group, user, profile, binding, host := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO group_route_policies VALUES ($1,$2)`, group, policy)
	exec(`INSERT INTO users VALUES ($1,'active',NULL,NULL)`, user)
	exec(`INSERT INTO group_members VALUES ($1,$2)`, group, user)
	check("xray", "") // A grant on an unrelated squad has no effect.
	exec(`INSERT INTO profiles VALUES ($1,true,'xray')`, profile)
	exec(`INSERT INTO profile_node_bindings VALUES ($1,$2,$3,true)`, binding, profile, pair.from)
	exec(`INSERT INTO hosts VALUES ($1,$2,true)`, host, binding)
	exec(`INSERT INTO group_profiles VALUES ($1,$2)`, group, profile)
	check("xray", "GRE_POLICY_UNSUPPORTED")
	check("hysteria", "")
	exec(`INSERT INTO group_hosts VALUES ($1,$2)`, group, uuid.New())
	check("xray", "")
	exec(`DELETE FROM group_hosts`)
	exec(`INSERT INTO group_cascade_exits VALUES ($1,$2,$3,NULL)`, group, cascade, uuid.New())
	check("xray", "")
	exec(`UPDATE group_cascade_exits SET direction_id=$1`, direction)
	check("xray", "GRE_POLICY_UNSUPPORTED")
	exec(`INSERT INTO group_cascades_off VALUES ($1,$2)`, group, cascade)
	check("xray", "")
	exec(`DELETE FROM group_cascades_off`)
	exec(`UPDATE users SET expire_at=now()-interval '1 second' WHERE id=$1`, user)
	check("xray", "")
	exec(`INSERT INTO cascade_positions VALUES ($1, '{"underlay":"direct"}')`, cascade)
	exec(`INSERT INTO cascade_directions VALUES ($1, '{"underlay":"awg"}')`, cascade)
	if gre, err := q.HasStoredGRE(ctx, cascade); err != nil || gre {
		t.Fatalf("direct/AWG classified as GRE: %t %v", gre, err)
	}
	exec(`UPDATE cascade_directions SET link_params='{"underlay":"gre"}' WHERE cascade_id=$1`, cascade)
	if gre, err := q.HasStoredGRE(ctx, cascade); err != nil || !gre {
		t.Fatalf("stored GRE direction was missed: %t %v", gre, err)
	}
}
