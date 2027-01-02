package parity_test

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The second installer runs its jobs serially. Only the fixture's
// private worker pool is interrupted, never River, the lookup listener
// or another PostgreSQL session. No database administration privileges.
type portSession struct {
	conn net.Conn
	pid  uint32
}

func affirmativeBeforeLoss(t *testing.T) int {
	t.Helper()
	switch os.Getenv("ICESLAB_E4_PORT_SESSION_AFTER") {
	case "":
		return 0
	case "1":
		return 1
	case "2":
		return 2
	case "3":
		return 3
	case "4":
		return 4
	case "5":
		return 5
	case "6":
		return 6
	default:
		t.Fatal("invalid ARM session barrier")
		return 0
	}
}

func openLossLab() bool { return os.Getenv("ICESLAB_E4_PORT_OPEN_LOSS") == "1" }
func outageTransport() string {
	if os.Getenv("ICESLAB_E4_PORT_LIVE_UDP") == "1" {
		return "udp"
	}
	return "tcp"
}

func sessionLossLab() bool { return os.Getenv("ICESLAB_E4_PORT_SESSION_LOSS") == "1" }

func portSessionPool(t *testing.T, f productAccessOperator) (*pgxpool.Pool, *atomic.Pointer[portSession]) {
	t.Helper()
	if !sessionLossLab() {
		return f.pool, nil
	}
	var active atomic.Pointer[portSession]
	cfg := f.pool.Config()
	if cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Database != "iceslab_product_access_test" ||
		os.Getenv("ICESLAB_E4_PORT_SCHEDULED") != "1" {
		t.Fatal("session loss requires isolated port lab")
	}
	cfg.MaxConns, cfg.MinConns, cfg.MinIdleConns = 1, 0, 0
	after := cfg.AfterConnect
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		if after != nil {
			if err := after(ctx, c); err != nil {
				return err
			}
		}
		active.Store(&portSession{c.PgConn().Conn(), c.PgConn().PID()})
		return nil
	}
	pool, err := pgxpool.NewWithConfig(f.ctx, cfg)
	if err != nil {
		t.Fatal("installer session pool")
	}
	return pool, &active
}

// Observe an actual row lock before closing the client socket. Require
// disappearance of the backend AND a fresh lock on the same pinned row
// before letting the exit perform its independent authorization.
func (s *portSession) disconnect(t *testing.T, f productAccessOperator, id, installation uuid.UUID) {
	t.Helper()
	if s == nil || s.conn == nil || s.pid == 0 {
		t.Fatal("missing ARM session")
	}
	ctx, cancel := context.WithTimeout(f.ctx, 600*time.Millisecond)
	defer cancel()
	const row = `SELECT r.id FROM panel.awg_port_reservations r
 JOIN panel.awg_port_anchors a ON a.installation_id=r.installation_id
 WHERE r.id=$1 AND r.installation_id=$2 AND r.phase='applying' AND r.revision=2
 AND octet_length(a.intent)=32 FOR UPDATE OF r NOWAIT`
	var waiting bool
	if f.pool.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_stat_activity WHERE pid=$1 AND datname=current_database()
 AND state='idle in transaction' AND backend_xid IS NOT NULL)`, s.pid).Scan(&waiting) != nil || !waiting {
		t.Fatal("missing active ARM transaction")
	}
	var matched uuid.UUID
	var blocked *pgconn.PgError
	if e := f.pool.QueryRow(ctx, row, id, installation).Scan(&matched); !errors.As(e, &blocked) || blocked.Code != "55P03" {
		t.Fatal("missing ARM reservation lock")
	}
	if s.conn.Close() != nil {
		t.Fatal("disconnect ARM session")
	}
	for {
		var gone bool
		if f.pool.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM pg_stat_activity WHERE pid=$1)`, s.pid).Scan(&gone) != nil {
			t.Fatal("ARM session still present")
		}
		if gone {
			break
		}
		time.Sleep(3 * time.Millisecond)
	}
	if f.pool.QueryRow(ctx, row, id, installation).Scan(&matched) != nil || matched != id {
		t.Fatal("ARM reservation remained locked")
	}
}

// Keep a single RepeatableRead snapshot across the loss. The pinned
// publication stays the same, but the lock manager must report the loss.
// Then hold one key on each of two unrelated connections during both
// actual mTLS lookups. A union of unrelated locks must never authorize ARM.
func checkLostPortSession(t *testing.T, f productAccessOperator, s *portSession, id, installation uuid.UUID, signal, wait func(string)) {
	t.Helper()
	if s == nil || s.conn == nil || s.pid == 0 {
		t.Fatal("missing session for split lock check")
	}
	ctx, cancel := context.WithTimeout(f.ctx, 850*time.Millisecond)
	defer cancel()
	tx, err := f.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal("session observer")
	}
	defer tx.Rollback(context.Background())
	p := awgports.Publication{Request: awgports.Request{ID: id}, Installation: installation}
	var intent []byte
	if tx.QueryRow(ctx, "SELECT intent FROM panel.awg_port_anchors WHERE installation_id=$1", installation).Scan(&intent) != nil || len(intent) != 32 ||
		p.CheckArmSession(ctx, tx) != nil {
		t.Fatal("session not visible during ARM")
	}
	other := p
	other.Request.ID = uuid.New()
	if other.CheckArmSession(ctx, tx) == nil {
		t.Fatal("unrelated session accepted")
	}
	payload := append([]byte("iceslab.awg-port.arm.v1"), id[:]...)
	payload = append(payload, installation[:]...)
	sum := sha256.Sum256(append(payload, intent...))
	keys := [2]int64{int64(binary.BigEndian.Uint64(sum[:8])), int64(binary.BigEndian.Uint64(sum[8:16]))}
	// Prove both keys are actually held by this installer, independently
	// of the production check, before cutting its connection.
	for _, key := range keys {
		var locked bool
		if tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_locks WHERE pid=$1 AND locktype='advisory'
         AND granted AND mode='ExclusiveLock' AND objsubid=1 AND (classid::bigint<<32 | objid::bigint)=$2)`, s.pid, key).Scan(&locked) != nil || !locked {
			t.Fatal("installer lock identity")
		}
	}
	s.disconnect(t, f, id, installation)
	if p.CheckArmSession(ctx, tx) == nil {
		t.Fatal("dead session accepted")
	}
	for _, key := range keys {
		holder, e := pgx.ConnectConfig(ctx, f.pool.Config().ConnConfig.Copy())
		if e != nil {
			t.Fatal("split session connect")
		}
		defer holder.Close(context.Background())
		separate, e := holder.Begin(ctx)
		if e != nil {
			t.Fatal("split session begin")
		}
		defer separate.Rollback(context.Background())
		var held bool
		if separate.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1::bigint)", key).Scan(&held) != nil || !held {
			t.Fatal("split session lock")
		}
		if p.CheckArmSession(ctx, tx) == nil || ctx.Err() != nil {
			t.Fatal("partial or split session accepted")
		}
	}
	signal("session.split")
	signal("session.gone")
	wait("session.returned")
	if ctx.Err() != nil {
		t.Fatal("late session observation")
	}
}
