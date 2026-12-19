package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract/statspoll"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const exitAfterStatsCommit = 73

// The isolated child runs only one poll. Exit after PostgreSQL replies to COMMIT,
// before pollStats can update RAM or send POST /stats. No production fault hook.
type crashAtCommit struct {
	receiptTx atomic.Pointer[pgx.Conn]
}

func (c *crashAtCommit) TraceQueryStart(ctx context.Context, conn *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	// Arm only the transaction that writes the receipt, even if claiming
	// the lease or reading credentials later acquires its own transaction.
	if strings.HasPrefix(q.SQL, "-- name: FinishPoll ") && conn.PgConn().TxStatus() == 'T' {
		c.receiptTx.Store(conn)
	}
	return ctx
}

func (c *crashAtCommit) TraceQueryEnd(_ context.Context, conn *pgx.Conn, end pgx.TraceQueryEndData) {
	if c.receiptTx.Load() != conn {
		return
	}
	if end.Err != nil || end.CommandTag.String() == "ROLLBACK" {
		c.receiptTx.Store(nil)
		return
	}
	if end.CommandTag.String() == "COMMIT" {
		os.Exit(exitAfterStatsCommit)
	}
}

func TestStatsCommitChild(t *testing.T) {
	if os.Getenv("ICESLAB_STATS_COMMIT_CHILD") != "1" {
		t.Skip("only launched by TestPollStatsPanelRestart")
	}
	cfg, err := pgxpool.ParseConfig(pollFixtureDSN(t) + "?sslmode=disable")
	if err != nil {
		t.Fatal("invalid test database")
	}
	cfg.ConnConfig.Tracer = &crashAtCommit{}
	db, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal("open test database")
	}
	defer db.Close()
	id, err := uuid.Parse(os.Getenv("ICESLAB_STATS_NODE"))
	if err != nil {
		t.Fatal(err)
	}
	slot, err := time.Parse(time.RFC3339, os.Getenv("ICESLAB_STATS_SLOT"))
	if err != nil {
		t.Fatal(err)
	}
	n := fleet.PollNode{ID: id, ConsumptionMultiplierTenths: 10}
	if err = db.QueryRow(t.Context(), "SELECT address FROM nodes WHERE id=$1 AND name=$2", id, id.String()).Scan(&n.Address); err != nil {
		t.Fatal("missing test node")
	}
	if host, _, err := net.SplitHostPort(n.Address); err != nil || host != "127.0.0.1" {
		t.Fatal("expected loopback agent")
	}
	if err = pollTestRuntime(db).pollStats(t.Context(), n, slot); err != nil {
		t.Fatal(err)
	}
	t.Fatal("poll returned without the COMMIT barrier")
}

func pollTestRuntime(db *pgxpool.Pool) *standScheduleRuntime {
	return &standScheduleRuntime{pool: db, nodes: fleet.NewNodes(db), meter: statspoll.NewWriter(db), logger: slog.Default(), state: make(map[uuid.UUID]*statspoll.State)}
}

func TestPollStatsPanelRestart(t *testing.T) {
	if os.Getenv("ICESLAB_STATS_NODE_TEST") == "" || os.Getenv("XRAY_BIN") == "" {
		t.Skip("requires node fixture and Xray")
	}
	ctx, db, user, node, server, _ := newPollFixture(t)
	dir := pollIdentityDir(t, server)
	fixture := statsProcessFixture{binary: "XRAY_BIN", protocol: "shadowsocks", engine: "xray"}
	address, stop := startPollProcess(t, ctx, dir, user, node, false, fixture)
	n := fleet.PollNode{ID: node, Address: address, ConsumptionMultiplierTenths: 10}
	insertPollFixture(t, ctx, db, user, n)
	slot := time.Now().UTC().Truncate(time.Second)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(ctx, exe, "-test.run=^TestStatsCommitChild$", "-test.timeout=30s")
	child.Env = []string{"ICESLAB_STATS_COMMIT_CHILD=1", "ICESLAB_POLL_LOSS_TEST_DATABASE_URL=" + pollFixtureDSN(t), "ICESLAB_STATS_NODE=" + node.String(), "ICESLAB_STATS_SLOT=" + slot.Format(time.RFC3339)}
	child.Dir = dir
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	var exit *exec.ExitError
	if err = child.Run(); !errors.As(err, &exit) || exit.ExitCode() != exitAfterStatsCommit {
		t.Fatalf("missing post-commit crash: %v", err)
	}
	var pendingHash [sha256.Size]byte
	check := func(at time.Time, after string, pending bool) string {
		t.Helper()
		bytes := int64(len("iceslab-stats-fixture-traffic"))
		if !pending {
			bytes += int64(len("second-echo-after-commit"))
		}
		var receipt uuid.UUID
		var ok bool
		err := db.QueryRow(ctx, `SELECT observation_id, lease_token IS NULL AND scheduled_at=$3
 AND (SELECT used_traffic_bytes=2*$4::bigint AND lifetime_traffic_bytes=2*$4::bigint FROM user_traffic WHERE user_id=$2)
 AND (SELECT sum(bytes_in)=$4::bigint AND sum(bytes_out)=$4::bigint FROM node_user_usage_history WHERE node_id=$1 AND user_id=$2)
 AND (SELECT sum(upload_bytes)=$4::bigint AND sum(download_bytes)=$4::bigint FROM node_usage_history WHERE node_id=$1)
 FROM node_stats_poll_cursors WHERE node_id=$1`, node, user, at, bytes).Scan(&receipt, &ok)
		if err != nil || !ok || receipt == uuid.Nil {
			t.Fatal("wrong slot, lease or traffic after panel crash", err)
		}
		data, err := os.ReadFile(filepath.Join(dir, "inbounds.json.stats-pending"))
		var b struct {
			ID, After string
			Body      json.RawMessage
		}
		if err != nil || json.Unmarshal(data, &b) != nil || b.After != after || b.ID != hex.EncodeToString(receipt[:]) || len(b.Body) == 0 || (string(b.Body) != "null") != pending {
			t.Fatal("node and panel disagree about the committed observation")
		}
		if pending {
			var sample fleet.PollStats
			if json.Unmarshal(b.Body, &sample) != nil || len(sample.Users) != 1 || sample.Users[0].UserID != user.String() ||
				sample.Users[0].Protocol != fixture.protocol || sample.Users[0].Engine != fixture.engine ||
				sample.Users[0].BytesIn != bytes || sample.Users[0].BytesOut != bytes {
				t.Fatal("unexpected pending traffic")
			}
			sum := sha256.Sum256(data)
			if pendingHash != ([sha256.Size]byte{}) && sum != pendingHash {
				t.Fatal("duplicate slot changed the pending journal")
			}
			pendingHash = sum
		}
		return b.ID
	}
	first := check(slot, "initial", true)
	stop()
	if err = pollTestRuntime(db).pollStats(ctx, n, slot); err != nil || check(slot, "initial", true) != first {
		t.Fatal("duplicate slot re-polled offline agent", err)
	}
	// A second real echo after restarting both processes must be counted once.
	// Distinct sizes catch replaying the old bytes instead of reading the new interval.
	fixture.secondEcho = true
	n.Address, stop = startPollProcess(t, ctx, dir, user, node, false, fixture)
	if _, err = db.Exec(ctx, "UPDATE nodes SET address=$2 WHERE id=$1", node, n.Address); err != nil {
		t.Fatal(err)
	}
	next := slot.Add(time.Minute)
	if err = pollTestRuntime(db).pollStats(ctx, n, next); err != nil {
		t.Fatal(err)
	}
	stop()
	if check(next, first, false) == first {
		t.Fatal("no new observation")
	}
}
