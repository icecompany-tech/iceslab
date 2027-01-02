package parity_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	panelapp "github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The ordinary PG16/mTLS matrix runs this without the kernel lab.
// Keep the same MVCC snapshot before, during and after each transaction.
// Only a live issuer can support the reverse check after intent pinning.
func checkArmLifetime(t *testing.T, f productAccessOperator, p awgports.Publication, intent [32]byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, 2*time.Second)
	defer cancel()
	observer, err := f.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal("arm observer transaction")
	}
	defer observer.Rollback(context.Background())
	expect := func(live bool) {
		t.Helper()
		err := p.CheckArmSession(ctx, observer)
		if (err == nil) != live || ctx.Err() != nil {
			t.Fatalf("unexpected ARM session, expected live=%t", live)
		}
	}
	expect(false)
	for _, commit := range []bool{false, true} {
		issuer, err := f.pool.Begin(ctx)
		if err != nil {
			t.Fatal("arm issuing transaction")
		}
		defer issuer.Rollback(context.Background())
		wrong := intent
		wrong[0] ^= 1
		if _, err := p.LockDispatch(ctx, issuer, wrong); err == nil {
			t.Fatal("foreign intent accepted")
		}
		expect(false)
		if _, err := p.LockDispatch(ctx, issuer, intent); err != nil {
			t.Fatal("arm issuer lock")
		}
		if p.CheckArmSession(ctx, issuer) == nil {
			t.Fatal("issuer counted itself as observer")
		}
		expect(true)
		if commit {
			err = issuer.Commit(ctx)
		} else {
			err = issuer.Rollback(ctx)
		}
		if err != nil {
			t.Fatal("arm issuer end")
		}
		expect(false)
	}
}

// The HTTP path and PostgreSQL are real. The port agent's responses are
// synthetic. This does not establish that packets traversed a tunnel.
func checkSentAWGPort(t *testing.T, f productAccessOperator, device, id uuid.UUID, payload map[string]any, foreign string) {
	t.Helper()
	f.advanceCache(time.Minute + time.Second)
	path := awgPortPath(device, id)
	nextID := uuid.New()
	successor := awgPortPath(device, nextID)
	var p awgports.Publication
	txdo := func(fn func(pgx.Tx) error) error {
		return pgx.BeginTxFunc(f.ctx, f.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, fn)
	}
	if err := txdo(func(tx pgx.Tx) error {
		var err error
		p, err = panelapp.BeginAWGPortApplication(f.ctx, tx, device, id, 1)
		return err
	}); err != nil {
		t.Fatalf("dispatch failed: %T", err)
	}
	check := func(phase string, version int64, slots int) {
		t.Helper()
		code, body := f.request(t, true, http.MethodGet, path, nil, f.origin)
		if code != 200 || readAWGPortSnapshot(t, body) != (awgPortSnapshot{Version: version, Status: phase}) {
			t.Fatal("unexpected dispatch state")
		}
		var n int
		if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM panel.awg_port_reservation_slots WHERE reservation_id=$1", id).Scan(&n); err != nil || n != slots {
			t.Fatal("unexpected slot count")
		}
	}
	check("applying", 2, 3)
	intent := sha256.Sum256([]byte(uuid.NewString()))
	pin := func(tx pgx.Tx) error { return awgports.PinIntent(f.ctx, tx, p, intent) }
	recoverIntent := func(tx pgx.Tx) error { return awgports.RecoverWithdrawalIntent(f.ctx, tx, p, intent) }
	if txdo(recoverIntent) == nil {
		t.Fatal("recovery accepted during application")
	}
	if err := txdo(pin); err != nil {
		t.Fatalf("pin failed: %T", err)
	}
	if txdo(pin) == nil {
		t.Fatal("duplicate authorization")
	}
	checkArmLifetime(t, f, p, intent)
	status, body := f.request(t, true, http.MethodPut, path, map[string]any{"action": "revoke", "expectedVersion": 2}, f.origin)
	if status != 200 || readAWGPortSnapshot(t, body) != (awgPortSnapshot{Version: 3, Status: "withdrawing"}) {
		t.Fatal("lost application ACK released ports")
	}
	check("withdrawing", 3, 3)
	_, err := f.pool.Exec(f.ctx, "UPDATE panel.awg_port_reservations SET phase='released',revision=4 WHERE id=$1", id)
	var db *pgconn.PgError
	if !errors.As(err, &db) || db.ConstraintName != "awg_port_cleanup_required" {
		t.Fatal("sent reservation released without cleanup")
	}
	// An installation and the public fields of its journal are not a cleanup result.
	forged := uuid.New()
	err = txdo(func(tx pgx.Tx) error {
		_, e := tx.Exec(f.ctx, "UPDATE panel.awg_port_reservations SET phase='released',revision=4,cleanup_id=$2,cleanup_intent=$3 WHERE id=$1", id, forged, intent[:])
		if e == nil {
			return errors.New("accepted fabricated ticket")
		}
		return e
	})
	if !errors.As(err, &db) || db.ConstraintName != "awg_port_cleanup_required" {
		t.Fatal("release with fabricated ticket")
	}
	ack := awgports.CleanupReceipt{Reservation: id, Exit: p.Proof.ExitNodeID, Generation: p.Generation, Installation: p.Installation, Attempt: uuid.New(), Withdrawal: 3, Intent: intent}
	seal := func(a *awgports.CleanupReceipt) {
		a.RecordSHA256 = sha256.Sum256(append(a.Intent[:], a.Attempt[:]...))
	}
	seal(&ack)
	finish := func(pub awgports.Publication, a awgports.CleanupReceipt) error {
		return txdo(func(tx pgx.Tx) error {
			s, err := awgports.ConfirmCleanup(f.ctx, tx, pub, a)
			if err == nil && s != (awgports.Status{Status: "released", Version: 4}) {
				t.Fatal("bad receipt result")
			}
			return err
		})
	}
	for _, change := range []func(*awgports.CleanupReceipt){
		func(a *awgports.CleanupReceipt) { a.Installation = uuid.New() },
		func(a *awgports.CleanupReceipt) { a.Generation = uuid.New() },
		func(a *awgports.CleanupReceipt) { a.Exit = uuid.New() },
		func(a *awgports.CleanupReceipt) { a.Reservation = uuid.New() },
		func(a *awgports.CleanupReceipt) { a.Attempt = uuid.Nil },
		func(a *awgports.CleanupReceipt) { a.Withdrawal++ },
		func(a *awgports.CleanupReceipt) { a.Intent[0] ^= 1 },
	} {
		bad := ack
		change(&bad)
		seal(&bad)
		if !errors.Is(finish(p, bad), awgports.ErrChanged) {
			t.Fatal("accepted mismatched receipt")
		}
	}
	badRecord := ack
	badRecord.RecordSHA256[0] ^= 1
	if !errors.Is(finish(p, badRecord), awgports.ErrChanged) {
		t.Fatal("accepted damaged ticket")
	}
	wrong := p
	wrong.Request.PeerFirst++
	if !errors.Is(finish(wrong, ack), awgports.ErrChanged) {
		t.Fatal("foreign destination")
	}
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal("receipt transaction")
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err = awgports.ConfirmCleanup(f.ctx, tx, p, ack); err != nil {
		t.Fatal("receipt rollback setup")
	}
	check("withdrawing", 3, 3)
	if tx.Rollback(f.ctx) != nil {
		t.Fatal("receipt rollback")
	}
	expectAWGPortStatus(t, f, true, http.MethodPut, successor, payload, f.origin, 409)
	expectAWGPortStatus(t, f, true, http.MethodGet, successor, nil, f.origin, 404)
	check("withdrawing", 3, 3)
	checkPortCleanupExchange(t, f, p, ack, check, successor, payload, true, foreign)
	if finish(p, ack) != nil {
		t.Fatal("confirmed cleanup or replay failed")
	}
	check("released", 4, 0)
	ack.Attempt = uuid.New()
	seal(&ack)
	if !errors.Is(finish(p, ack), awgports.ErrChanged) {
		t.Fatal("different receipt replay")
	}
	code, data := f.request(t, true, http.MethodPut, successor, payload, f.origin)
	if code != 200 || readAWGPortSnapshot(t, data) != (awgPortSnapshot{Version: 1, Status: "reserved"}) {
		t.Fatalf("successor status %d", code)
	}
	// The second dispatch loses the journal reply until after revoke.
	id, path = nextID, successor
	previous := p
	if err := txdo(func(tx pgx.Tx) error {
		var err error
		p, err = panelapp.BeginAWGPortApplication(f.ctx, tx, device, id, 1)
		return err
	}); err != nil || p.Installation == previous.Installation {
		t.Fatal("replacement dispatch")
	}
	expectAWGPortStatus(t, f, true, http.MethodPut, path, map[string]any{"action": "revoke", "expectedVersion": 2}, f.origin, 200)
	check("withdrawing", 3, 3)
	intent = sha256.Sum256([]byte(uuid.NewString()))
	ack.Reservation, ack.Installation, ack.Attempt, ack.Intent = id, p.Installation, uuid.New(), intent
	seal(&ack)
	if txdo(pin) == nil || !errors.Is(finish(p, ack), awgports.ErrChanged) {
		t.Fatal("late application accepted or cleanup without journal")
	}
	// Exercise rollback before asking the agent for the lost journal.
	stop := errors.New("rollback recovered anchor")
	if err := txdo(func(tx pgx.Tx) error {
		if err := recoverIntent(tx); err != nil {
			return err
		}
		return stop
	}); !errors.Is(err, stop) {
		t.Fatal("withdrawal journal rollback")
	}
	check("withdrawing", 3, 3)
	checkPortCleanupExchange(t, f, p, ack, check, awgPortPath(device, uuid.New()), payload, false, foreign)
	if txdo(recoverIntent) == nil || finish(p, ack) != nil {
		t.Fatal("cleanup after withdrawal recovery")
	}
	check("released", 4, 0)
}
