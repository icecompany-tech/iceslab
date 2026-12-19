package app

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

type editQueueProbe struct {
	calls   int
	failure error
}

func (q *editQueueProbe) EnqueueInboundSync(context.Context, pgx.Tx, uuid.UUID) error {
	q.calls++
	return q.failure
}

func TestNodeEditPersistence(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires migrated PANEL_TEST_DATABASE_URL")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	node := uuid.New()
	label := "edit-" + node.String()
	_, err = pool.Exec(ctx, `INSERT INTO nodes(id,name,address,domain,country_code,max_users,hardening,dns,heartbeat_secret,updated_at)
 VALUES($1,$2,$3,'old.invalid','NL',7,'{}','{}','fixture',now())`, node, label, label+".invalid")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := pool.Exec(ctx, "DELETE FROM nodes WHERE id=$1", node); err != nil {
			t.Error(err)
		}
	}()
	q := &editQueueProbe{}
	w := nodeUpdateWriter{pool: pool, queue: q}
	update := func(raw string) error {
		t.Helper()
		patch, err := parseNodeUpdate([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		return w.Update(ctx, node, patch)
	}
	if err := update(`{"name":"` + label + `-renamed","consumptionMultiplier":1.2}`); err != nil {
		t.Fatal(err)
	}
	initial := func() {
		t.Helper()
		var ok bool
		err := pool.QueryRow(ctx, `SELECT name=$2 AND country_code='NL' AND domain='old.invalid' AND max_users=7
    AND hardening='{}'::jsonb AND dns='{}'::jsonb AND consumption_multiplier_tenths=12 AND desired_revision=0
    FROM nodes WHERE id=$1`, node, label+"-renamed").Scan(&ok)
		if err != nil || !ok {
			t.Fatalf("omitted fields or revision changed: %v", err)
		}
	}
	initial()
	if q.calls != 0 {
		t.Fatal("metadata edit queued an inbound sync")
	}
	const clear = `{"domain":null,"countryCode":null,"maxUsers":null,"dns":null,"hardening":null}`
	q.failure = errors.New("synthetic queue failure")
	if err := update(clear); !errors.Is(err, q.failure) {
		t.Fatalf("missing enqueue failure: %v", err)
	}
	initial()
	q.failure = nil
	if err := update(clear); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err = pool.QueryRow(ctx, `SELECT country_code IS NULL AND domain IS NULL AND max_users IS NULL AND hardening IS NULL
 AND dns IS NULL AND desired_revision=1 AND config_changed_at=link_changed_at FROM nodes WHERE id=$1`, node).Scan(&ok)
	if err != nil || !ok || q.calls != 2 {
		t.Fatalf("explicit reset or enqueue failed: %v calls=%d", err, q.calls)
	}
	if _, err := pool.Exec(ctx, "UPDATE nodes SET deleted_at=now() WHERE id=$1", node); err != nil {
		t.Fatal(err)
	}
	for _, fn := range []func(pgx.Tx) error{
		func(tx pgx.Tx) error { return fleet.RegisterNodeWarp(ctx, tx, node, []byte(`{}`)) },
		func(tx pgx.Tx) error { return fleet.DisableNodeWarp(ctx, tx, node) },
	} {
		err := pgx.BeginFunc(ctx, pool, fn)
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("deleted WARP target: %v", err)
		}
	}
}

func TestNodePolicyAttachRefusesWithoutSideEffects(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires migrated PANEL_TEST_DATABASE_URL")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	node, policy, rule := uuid.New(), uuid.New(), uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at)
VALUES($1,$2,$3,'fixture',now())`, node, "fit-"+node.String(), "fit-"+node.String()+".invalid"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO node_policies(id,name,updated_at) VALUES($1,$2,now())`, policy, "fit-"+policy.String()); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO node_policy_rules(id,policy_id,position,enabled,action_kind,updated_at)
VALUES($1,$2,0,true,'warp',now())`, rule, policy); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, "DELETE FROM nodes WHERE id=$1", node)
		_, _ = pool.Exec(ctx, "DELETE FROM node_policy_rules WHERE id=$1", rule)
		_, _ = pool.Exec(ctx, "DELETE FROM node_policies WHERE id=$1", policy)
	})
	q := &editQueueProbe{}
	w := nodeUpdateWriter{pool: pool, queue: q}
	patch, err := parseNodeUpdate([]byte(`{"policyId":"` + policy.String() + `"}`))
	if err != nil {
		t.Fatal(err)
	}
	err = w.Update(ctx, node, patch)
	var refusal *kernel.Refusal
	if !errors.As(err, &refusal) || refusal.Code != "POLICY_DOES_NOT_FIT_NODE" {
		t.Fatalf("attach refusal = %v", err)
	}
	var unchanged bool
	if err := pool.QueryRow(ctx, `SELECT policy_id IS NULL AND desired_revision=0 FROM nodes WHERE id=$1`, node).Scan(&unchanged); err != nil {
		t.Fatal(err)
	}
	if !unchanged || q.calls != 0 {
		t.Fatalf("refused attach had side effects: unchanged=%v queue=%d", unchanged, q.calls)
	}
}
