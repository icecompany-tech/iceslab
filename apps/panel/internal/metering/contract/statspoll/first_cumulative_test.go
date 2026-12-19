package statspoll

import (
	"context"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestFirstCumulativePollAfterLostResponse(t *testing.T) {
	dsn := os.Getenv("STATSPOLL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated migrated STATSPOLL_TEST_DATABASE_URL")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") ||
		(u.Hostname() != "127.0.0.1" && u.Hostname() != "::1") || u.Port() == "" ||
		u.Path != "/iceslab_statspoll_test" || (u.RawQuery != "" && u.RawQuery != "sslmode=disable") || u.Fragment != "" {
		t.Fatal("expected dedicated loopback iceslab_statspoll_test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open isolated postgres")
	}
	t.Cleanup(db.Close)
	var correctDB bool
	if err := db.QueryRow(ctx, "SELECT current_database()='iceslab_statspoll_test'").Scan(&correctDB); err != nil || !correctDB {
		t.Fatal("confirm isolated statspoll database")
	}

	user, node := uuid.New(), uuid.New()
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		for _, table := range []string{"panel.node_counter_snapshots", "node_stats_poll_cursors", "node_user_traffic_snapshot", "node_user_usage_history", "node_usage_history", "node_minute_traffic"} {
			if _, err := db.Exec(cleanup, "DELETE FROM "+table+" WHERE node_id=$1", node); err != nil {
				t.Errorf("remove synthetic rows from %s: %v", table, err)
			}
		}
		if _, err := db.Exec(cleanup, "DELETE FROM users WHERE id=$1", user); err != nil {
			t.Error("remove synthetic user", err)
		}
		if _, err := db.Exec(cleanup, "DELETE FROM nodes WHERE id=$1", node); err != nil {
			t.Error("remove synthetic node", err)
		}
	})
	if _, err := db.Exec(ctx, `INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at)
		VALUES($1,$2,$3,$4,now())`, node, node.String(), node.String()+".invalid", []byte("synthetic")); err != nil {
		t.Fatal("insert synthetic node", err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO users(id,short_id,username,subscription_token,hysteria_password,
		amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at)
		VALUES($1,$2,$3,$3,$3,$3,$3,$3,$1,now())`, user, user.String()[:16], user.String()); err != nil {
		t.Fatal("insert synthetic user", err)
	}

	writer := NewWriter(db)
	claim := func(at time.Time) Claim {
		t.Helper()
		got, err := writer.Claim(ctx, node, &at)
		if err != nil || got == nil {
			t.Fatalf("claim poll: %v", err)
		}
		return *got
	}
	commit := func(c Claim, in, out int64) {
		t.Helper()
		at := *c.ScheduledAt
		sample := Sample{
			At: at, StartedAt: at, FinishedAt: at, MultiplierTenths: 10, Cumulative: true,
			Users: []User{{UserID: user, Protocol: "xray", Engine: "xray", BytesIn: in, BytesOut: out, Cumulative: new(true)}},
		}
		err := pgx.BeginTxFunc(ctx, db, pgx.TxOptions{}, func(tx pgx.Tx) error {
			next, err := writer.Apply(ctx, tx, c, sample, nil)
			if err == nil && next == nil {
				t.Error("owned poll did not produce a committed state")
			}
			return err
		})
		if err != nil {
			t.Fatal("commit cumulative sample", err)
		}
	}
	assertBaseline := func(in, out int64) {
		t.Helper()
		var gotIn, gotOut int64
		err := db.QueryRow(ctx, `SELECT cum_in,cum_out FROM node_user_traffic_snapshot
			WHERE node_id=$1 AND user_id=$2 AND protocol='xray' AND engine='xray'`, node, user).Scan(&gotIn, &gotOut)
		if err != nil || gotIn != in || gotOut != out {
			t.Fatalf("baseline %d/%d, want %d/%d: %v", gotIn, gotOut, in, out, err)
		}
	}

	start := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	lost := claim(start)
	// The response never reached the writer. The scheduler releases the lease
	// without providing a sample or advancing the observation.
	if err := writer.Release(ctx, lost); err != nil {
		t.Fatal("release poll after lost response", err)
	}
	var baselines int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM node_user_traffic_snapshot WHERE node_id=$1 AND user_id=$2", node, user).Scan(&baselines); err != nil || baselines != 0 {
		t.Fatalf("lost response created a baseline: count=%d err=%v", baselines, err)
	}

	first := claim(start.Add(time.Minute))
	if first.Previous != nil {
		t.Fatal("lost response advanced the observation")
	}
	// A since-start total cannot say how many bytes belonged to the lost poll
	// or when they were used. Record this as the first observed baseline.
	commit(first, 100, 200)
	assertBaseline(100, 200)
	var traffic, history int
	if err := db.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM user_traffic WHERE user_id=$1),
		(SELECT count(*) FROM node_user_usage_history WHERE node_id=$2 AND user_id=$1)`, user, node).Scan(&traffic, &history); err != nil || traffic != 0 || history != 0 {
		t.Fatalf("first baseline recorded usage or presence: traffic=%d history=%d err=%v", traffic, history, err)
	}

	at := start.Add(2 * time.Minute)
	next := claim(at)
	if next.Previous == nil || *next.Previous != first.receipt() {
		t.Fatal("next poll did not see the committed baseline receipt")
	}
	commit(next, 107, 211)
	assertBaseline(107, 211)
	var used, lifetime, in, out int64
	var online, connected time.Time
	var connectedNode uuid.UUID
	err = db.QueryRow(ctx, `SELECT t.used_traffic_bytes,t.lifetime_traffic_bytes,t.online_at,
		t.first_connected_at,t.last_connected_node_id,h.bytes_in,h.bytes_out
		FROM user_traffic t JOIN node_user_usage_history h ON h.user_id=t.user_id
		WHERE t.user_id=$1 AND h.node_id=$2 AND h.date=$3::date`, user, node, at).Scan(&used, &lifetime, &online, &connected, &connectedNode, &in, &out)
	if err != nil {
		t.Fatal("read usage and presence after next sample", err)
	}
	if used != 18 || lifetime != 18 || in != 7 || out != 11 {
		t.Fatalf("next sample usage=%d lifetime=%d daily=%d/%d, want 18/18/7/11", used, lifetime, in, out)
	}
	if !online.Equal(at) || !connected.Equal(at) || connectedNode != node {
		t.Fatalf("next sample presence online=%v first=%v sameNode=%t, want %v", online, connected, connectedNode == node, at)
	}
}
