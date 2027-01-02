package observations

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestObservationBatchReplay(t *testing.T) {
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
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	node := uuid.New()
	if _, err = tx.Exec(ctx, `INSERT INTO nodes(id,name,address,domain,country_code,max_users,heartbeat_secret,updated_at)
 VALUES($1,$2,$3,$3,'NL',7,'fixture',now())`, node, node.String(), node.String()+".invalid"); err != nil {
		t.Fatal(err)
	}
	a, b := uuid.New(), uuid.New()
	for _, user := range []uuid.UUID{a, b} {
		if _, err = tx.Exec(ctx, `INSERT INTO users(id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at)
 VALUES($1,$2,$3,$4,'test','test','test','test',$5,now())`, user, user.String()[:8], "fixture-"+user.String()[:8], user.String(), uuid.New()); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	samples := []Sample{
		{ID: strings.Repeat("a", 32), UserID: a, At: now.Add(-time.Minute), Attempts: 2},
		{ID: strings.Repeat("b", 32), UserID: b, At: now, Attempts: 1},
		{ID: strings.Repeat("c", 32), UserID: a, At: now, Attempts: 3},
	}
	policy := ProcessPolicy{Threshold: 5, WindowHours: 1, Action: ActionNotify}
	run := func(changed int64, want ...uuid.UUID) {
		t.Helper()
		result, err := Process(ctx, tx, node, samples, map[uuid.UUID]bool{a: true, b: true}, policy, now)
		if err != nil || result.ChangedRows != changed {
			t.Fatalf("changed %d, want %d, err %v", result.ChangedRows, changed, err)
		}
		effects, err := ApplyEffects(ctx, tx, result, nil)
		if err != nil || !slices.Equal(effects.Notify, want) {
			t.Fatalf("unexpected notifications %v, want %v, err %v", effects.Notify, want, err)
		}
	}
	run(3, a)
	run(0)
	samples[0].Attempts++
	samples[1].Attempts = 5
	run(2, b)
	samples[1].Attempts = 1
	samples[2].UserID = b
	samples[2].Attempts = 8
	run(0)
	// Both users crossed the threshold once, even after reordered retries.
	var rows int
	if err = tx.QueryRow(ctx, `SELECT count(*) FROM torrent_samples WHERE node_id=$1 AND action='notify' AND observed_count=5 AND policy_threshold=5 AND policy_window_hours=1`, node).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("annotated rows %d, err %v", rows, err)
	}
}
