package schema

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pressly/goose/v3"
)

const pairSchemaTestDatabase = "iceslab_pair_schema_test"

func TestExitLeasePairSchemaPostgres(t *testing.T) {
	ctx := t.Context()
	dsn := os.Getenv("ICESLAB_PAIR_SCHEMA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a fresh loopback PostgreSQL 16 database")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Path != "/"+pairSchemaTestDatabase || u.RawQuery != "" || u.Fragment != "" {
		t.Fatal("unexpected pair-schema database target")
	}
	if port, err := strconv.ParseUint(u.Port(), 10, 16); err != nil || port == 0 {
		t.Fatal("missing pair-schema test port")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("open pair-schema test database")
	}
	defer func() { _ = db.Close() }()
	var fresh bool
	if err := db.QueryRowContext(ctx, `SELECT current_database()=$1
		AND inet_server_addr()='127.0.0.1'::inet
		AND current_setting('server_version_num')::int BETWEEN 160000 AND 169999
		AND to_regnamespace('panel') IS NULL
		AND to_regclass('public.users') IS NULL`, pairSchemaTestDatabase).Scan(&fresh); err != nil || !fresh {
		t.Fatal("refusing a non-fresh pair-schema database")
	}
	if _, err := db.ExecContext(ctx, "CREATE SCHEMA panel"); err != nil {
		t.Fatal(err)
	}
	modules, err := moduleMigrations()
	if err != nil {
		t.Fatal(err)
	}
	provider, err := providerFor(db, "provisioning", modules["provisioning"])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(ctx, 13); err != nil {
		t.Fatal(err)
	}

	old := pairLeaseFixture(1, 2, "xray", "192.0.2.10")
	if err := insertLegacyExitLease(ctx, db, old); err != nil {
		t.Fatalf("insert pre-pair single lease: %v", err)
	}
	if _, err := provider.UpTo(ctx, 14); err != nil {
		t.Fatal(err)
	}
	assertSingleSurvived(t, ctx, db, old.ID)
	if _, err := provider.Down(ctx); err != nil {
		t.Fatalf("down 14->13 with only a single lease: %v", err)
	}
	if _, err := provider.UpTo(ctx, 14); err != nil {
		t.Fatalf("up 13->14 after rollback: %v", err)
	}
	assertSingleSurvived(t, ctx, db, old.ID)

	pairA, pairB := validExitPair(10)
	if err := insertExitLeasePair(ctx, db, pairA, pairB); err != nil {
		t.Fatalf("insert valid reciprocal pair: %v", err)
	}
	assertPair(t, ctx, db, pairA, pairB)

	t.Run("orphan is rejected at commit", func(t *testing.T) {
		orphan, other := validExitPair(20)
		orphan.PairedID = uuid.New()
		if err := expectRejectedPairCode(t, ctx, db, orphan, other, "23503"); err != nil {
			t.Fatal(err)
		}
	})
	for name, mutate := range map[string]func(*exitLeaseFixture, *exitLeaseFixture){
		"foreign owner": func(a, b *exitLeaseFixture) { b.OwnerID = uuid.NewString() },
		"foreign user":  func(a, b *exitLeaseFixture) { b.UserID = uuid.NewString() },
		"foreign node":  func(a, b *exitLeaseFixture) { b.NodeID = uuid.NewString() },
		"foreign candidate": func(a, b *exitLeaseFixture) {
			b.CandidateID = uuid.NewString()
		},
		"foreign address": func(a, b *exitLeaseFixture) { b.PublicIP = "192.0.2.42" },
		"same protocol":   func(a, b *exitLeaseFixture) { b.Protocol = "xray" },
	} {
		t.Run(name, func(t *testing.T) {
			a, b := validExitPair(byte(30 + len(name)))
			mutate(&a, &b)
			want := "23503"
			switch name {
			case "foreign owner", "foreign user":
				want = "23514"
			case "same protocol":
				want = "23505"
			}
			if err := expectRejectedPairCode(t, ctx, db, a, b, want); err != nil {
				t.Fatal(err)
			}
		})
	}
	for name, statement := range map[string]string{
		"operation key change": "UPDATE panel.exit_leases SET operation_key='other-key' WHERE id=$1",
		"owner change":         "UPDATE panel.exit_leases SET owner_id='00000000-0000-4000-8000-000000000091' WHERE id=$1",
		"user change":          "UPDATE panel.exit_leases SET user_id='00000000-0000-4000-8000-000000000092' WHERE id=$1",
		"node change":          "UPDATE panel.exit_leases SET node_id='00000000-0000-4000-8000-000000000093' WHERE id=$1",
		"candidate change":     "UPDATE panel.exit_leases SET candidate_id='00000000-0000-4000-8000-000000000094' WHERE id=$1",
		"address change":       "UPDATE panel.exit_leases SET public_ip='192.0.2.22' WHERE id=$1",
	} {
		t.Run(name, func(t *testing.T) {
			expectUpdateSQLState(t, ctx, db, statement, pairA.ID, "23514")
		})
	}

	t.Run("single cannot occupy a paired address", func(t *testing.T) {
		single := pairLeaseFixture(40, 41, "xray", pairA.PublicIP)
		if err := insertExitLease(ctx, db, single); !hasSQLState(err, "23505") {
			t.Fatal("single lease reused an address occupied by a pair")
		}
	})
	t.Run("protocol transition is rejected", func(t *testing.T) {
		expectUpdateSQLState(t, ctx, db, "UPDATE panel.exit_leases SET protocol='xray' WHERE id=$1", pairB.ID, "23514")
	})
	t.Run("breaking reciprocal link is rejected", func(t *testing.T) {
		expectUpdateSQLState(t, ctx, db, "UPDATE panel.exit_leases SET paired_lease_id=NULL WHERE id=$1", pairA.ID, "23514")
	})
	t.Run("released first shoulder cannot be sold again", func(t *testing.T) {
		if _, err := db.ExecContext(ctx, "UPDATE panel.exit_leases SET state='released' WHERE id=$1", pairA.ID); err != nil {
			t.Fatal("release first shoulder: ", err)
		}
		expectUpdateSQLState(t, ctx, db, "UPDATE panel.exit_leases SET state='reserved' WHERE id=$1", pairA.ID, "23514")
		otherA, otherB := validExitPair(50)
		otherUser := uuid.NewString()
		otherA.UserID, otherA.OwnerID, otherB.UserID, otherB.OwnerID = otherUser, otherUser, otherUser, otherUser
		otherA.PublicIP, otherB.PublicIP = pairA.PublicIP, pairA.PublicIP
		if err := expectRejectedPairCode(t, ctx, db, otherA, otherB, "23505"); err != nil {
			t.Fatal("released address was sold to another pair")
		}
		directA, directB := validExitPair(54)
		directA.PublicIP, directB.PublicIP = pairA.PublicIP, pairA.PublicIP
		directA.State, directB.State = "released", "reserved"
		if err := expectRejectedPairCode(t, ctx, db, directA, directB, "23514"); err != nil {
			t.Fatal("direct SQL released shoulder bypassed the occupied address")
		}
	})

	if err := downPairRefused(ctx, provider); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "DELETE FROM panel.exit_leases WHERE id IN ($1,$2)", pairA.ID, pairB.ID); err != nil {
		t.Fatal("remove synthetic pair before rollback")
	}
	if _, err := provider.Down(ctx); err != nil {
		t.Fatalf("down 14 after pair removal: %v", err)
	}
}

type exitLeaseFixture struct {
	ID, PairedID                                   uuid.UUID
	UserID, OwnerID, NodeID, CandidateID, PublicIP string
	Protocol, State                                string
}

func pairLeaseFixture(id, user byte, protocol, ip string) exitLeaseFixture {
	u := uuid.UUID{6: 0x40, 8: 0x80, 15: user}
	return exitLeaseFixture{
		ID: uuid.UUID{6: 0x41, 8: 0x80, 15: id}, UserID: u.String(), OwnerID: u.String(),
		NodeID: uuid.UUID{6: 0x42, 8: 0x80, 15: 1}.String(), CandidateID: uuid.UUID{6: 0x43, 8: 0x80, 15: 1}.String(),
		PublicIP: ip, Protocol: protocol, State: "reserved",
	}
}

func validExitPair(seed byte) (exitLeaseFixture, exitLeaseFixture) {
	owner := uuid.UUID{6: 0x40, 8: 0x80, 15: seed}.String()
	node := uuid.UUID{6: 0x42, 8: 0x80, 15: 1}.String()
	candidate := uuid.UUID{6: 0x43, 8: 0x80, 15: 1}.String()
	ip := "192.0.2." + strconv.Itoa(100+int(seed))
	a := exitLeaseFixture{ID: uuid.UUID{6: 0x41, 8: 0x80, 15: seed}, UserID: owner, OwnerID: owner, NodeID: node, CandidateID: candidate, PublicIP: ip, Protocol: "xray", State: "reserved"}
	b := exitLeaseFixture{ID: uuid.UUID{6: 0x41, 8: 0x80, 15: seed + 1}, UserID: owner, OwnerID: owner, NodeID: node, CandidateID: candidate, PublicIP: ip, Protocol: "amneziawg", State: "reserved"}
	a.PairedID, b.PairedID = b.ID, a.ID
	return a, b
}

type exitLeaseExec interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func insertLegacyExitLease(ctx context.Context, db *sql.DB, lease exitLeaseFixture) error {
	return insertLease(ctx, db, lease, false)
}

func insertExitLease(ctx context.Context, db *sql.DB, lease exitLeaseFixture) error {
	return insertLease(ctx, db, lease, true)
}

func insertLease(ctx context.Context, exec exitLeaseExec, lease exitLeaseFixture, paired bool) error {
	state := lease.State
	if state == "" {
		state = "reserved"
	}
	columns := "id,operation_key,version,state,user_id,squad_id,pool_id,product,protocol,candidate_id,node_id,public_ip,expires_at,ttl_nanos,quarantine_nanos,request_digest,resource_scope,owner_id,candidate_weight,candidate_capacity,candidate_healthy,candidate_confirmed,candidate_state"
	values := "$1,$2,1,$3,$4,'','fixture','fixture',$5,$6,$7,$8,now()+interval '1 hour',$9,$10,$11,'fixture',$12,1,100,true,true,'confirmed'"
	if paired {
		values = "$1,$2,1,$3,$4,'','fixture','fixture',$5,$6,$7,$8,now()+interval '1 hour',$9,$10,$11,'personal',$12,1,100,true,true,'confirmed'"
	}
	args := []any{lease.ID, "pair-fixture-" + lease.ID.String(), state, lease.UserID, lease.Protocol, lease.CandidateID, lease.NodeID, lease.PublicIP, int64(time.Hour), int64(time.Minute), strings.Repeat("a", 64), lease.OwnerID}
	if paired {
		columns += ",paired_lease_id"
		values += ",$13"
		args = append(args, nullUUID(lease.PairedID))
	}
	_, err := exec.ExecContext(ctx, "INSERT INTO panel.exit_leases ("+columns+") VALUES ("+values+")", args...)
	return err
}

func insertExitLeasePair(ctx context.Context, db *sql.DB, a, b exitLeaseFixture) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "SET CONSTRAINTS ALL DEFERRED"); err == nil {
		err = insertLease(ctx, tx, a, true)
	}
	if err == nil {
		err = insertLease(ctx, tx, b, true)
	}
	if err == nil {
		err = tx.Commit()
	} else {
		_ = tx.Rollback()
	}
	return err
}

func expectRejectedPairCode(t *testing.T, ctx context.Context, db *sql.DB, a, b exitLeaseFixture, want string) error {
	t.Helper()
	if err := insertExitLeasePair(ctx, db, a, b); err != nil {
		if !hasSQLState(err, want) {
			return fmt.Errorf("pair rejection SQLSTATE=%q want %q: %w", sqlState(err), want, err)
		}
		return nil
	}
	_, _ = db.ExecContext(ctx, "DELETE FROM panel.exit_leases WHERE id IN ($1,$2)", a.ID, b.ID)
	return errors.New("invalid pair was accepted")
}

func expectUpdateSQLState(t *testing.T, ctx context.Context, db *sql.DB, statement string, id uuid.UUID, want string) {
	t.Helper()
	tx, err := db.BeginTx(ctx, nil)
	if err == nil {
		_, err = tx.ExecContext(ctx, statement, id)
		if err == nil {
			err = tx.Commit()
		} else {
			_ = tx.Rollback()
		}
	}
	if !hasSQLState(err, want) {
		t.Fatalf("mutation SQLSTATE=%q want %q", sqlState(err), want)
	}
}

func hasSQLState(err error, want string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == want
}

func sqlState(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

func assertSingleSurvived(t *testing.T, ctx context.Context, db *sql.DB, id uuid.UUID) {
	t.Helper()
	var paired *uuid.UUID
	if err := db.QueryRowContext(ctx, "SELECT paired_lease_id FROM panel.exit_leases WHERE id=$1", id).Scan(&paired); err != nil || paired != nil {
		t.Fatal("pre-pair single lease was not preserved")
	}
}

func assertPair(t *testing.T, ctx context.Context, db *sql.DB, a, b exitLeaseFixture) {
	t.Helper()
	var gotA, gotB, protocolA, protocolB string
	if err := db.QueryRowContext(ctx, "SELECT paired_lease_id,protocol FROM panel.exit_leases WHERE id=$1", a.ID).Scan(&gotA, &protocolA); err != nil || gotA != b.ID.String() || protocolA != "xray" {
		t.Fatal("first reciprocal lease is incorrect")
	}
	if err := db.QueryRowContext(ctx, "SELECT paired_lease_id,protocol FROM panel.exit_leases WHERE id=$1", b.ID).Scan(&gotB, &protocolB); err != nil || gotB != a.ID.String() || protocolB != "amneziawg" {
		t.Fatal("second reciprocal lease is incorrect")
	}
}

func downPairRefused(ctx context.Context, provider *goose.Provider) error {
	err := func() error { _, err := provider.Down(ctx); return err }()
	var pgErr *pgconn.PgError
	if err == nil {
		return errors.New("pair rollback unexpectedly succeeded")
	}
	if !errors.As(err, &pgErr) || pgErr.Code != "55000" {
		return errors.New("pair rollback was not refused with 55000")
	}
	return nil
}

func nullUUID(id uuid.UUID) any {
	if id == uuid.Nil {
		return nil
	}
	return id
}
