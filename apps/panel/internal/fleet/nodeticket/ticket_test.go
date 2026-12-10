package nodeticket

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Use the project's migrated test database. All writes are scoped to our new node.
type transactionClock struct{ at time.Time }

func (c *transactionClock) Now() time.Time { return c.at }

func TestNetworkTicketLifecycle(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires migrated PANEL_TEST_DATABASE_URL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open fixture")
	}
	defer db.Close()
	id := uuid.New()
	ident := "ticket-" + id.String()
	_, err = db.Exec(ctx, "INSERT INTO nodes(id,name,address,heartbeat_secret,updated_at) VALUES($1,$2,$3,'fixture',now())", id, ident, ident+".test")
	if err != nil {
		t.Fatal("insert fixture node", err)
	}
	defer func() {
		_, e := db.Exec(context.Background(), "DELETE FROM nodes WHERE id=$1", id)
		if e != nil {
			t.Error("release fixture", e)
		}
	}()
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	clock := kernel.FixedClock(now)
	newTicket := func(commit bool) Ticket {
		t.Helper()
		tx, e := db.Begin(ctx)
		if e != nil {
			t.Fatal(e)
		}
		defer tx.Rollback(ctx)
		tk, e := Issue(ctx, tx, id, clock)
		if e != nil {
			t.Fatal(e)
		}
		if commit {
			if e = tx.Commit(ctx); e != nil {
				t.Fatal(e)
			}
		}
		raw, e := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(tk.Token, "bs_"))
		if e != nil || len(raw) != 24 || len(tk.Token) != 35 || !tk.ExpiresAt.Equal(now.Add(15*time.Minute)) {
			t.Fatal("ticket shape or lifetime mismatch")
		}
		return tk
	}
	type check = func(context.Context, pgx.Tx, uuid.UUID) error
	checkID := func(_ context.Context, _ pgx.Tx, got uuid.UUID) error {
		if got != id {
			return errors.New("wrong node")
		}
		return nil
	}
	redeem := func(token string, c kernel.Clock, valid check) error {
		return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			got, e := Claim(ctx, tx, token, c, valid)
			if e == nil && got != id {
				return errors.New("wrong claimed node")
			}
			return e
		})
	}
	if e := redeem(newTicket(false).Token, clock, checkID); !errors.Is(e, ErrNotFound) {
		t.Fatalf("issue rollback: %v", e)
	}
	tk := newTicket(true)
	before := func() int {
		var n int
		if e := db.QueryRow(ctx, "SELECT count(*) FROM node_bootstrap_tokens WHERE node_id=$1 AND consumed_at IS NOT NULL", id).Scan(&n); e != nil {
			t.Fatal(e)
		}
		return n
	}
	for _, bad := range []string{"", "bf_" + strings.Repeat("x", 54), "bf#locator", "bs_" + strings.Repeat("y", 32)} {
		if e := redeem(bad, clock, checkID); !errors.Is(e, ErrNotFound) {
			t.Fatalf("invalid ticket scope: %v", e)
		}
	}
	if e := redeem(tk.Token, kernel.FixedClock(tk.ExpiresAt), checkID); !errors.Is(e, ErrExpired) {
		t.Fatalf("expiry: %v", e)
	}
	refused := errors.New("catalog unavailable")
	if e := redeem(tk.Token, clock, func(context.Context, pgx.Tx, uuid.UUID) error { return refused }); !errors.Is(e, refused) {
		t.Fatal("catalog failure suppressed")
	}
	// Validation may span the deadline. Recheck it while claiming.
	moved := &transactionClock{now}
	if e := redeem(tk.Token, moved, func(context.Context, pgx.Tx, uuid.UUID) error { moved.at = tk.ExpiresAt; return nil }); !errors.Is(e, ErrExpired) {
		t.Fatal("expired during validation")
	}
	// A caller aborting after a successful claim preserves the ticket.
	e := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		_, e := Claim(ctx, tx, tk.Token, clock, checkID)
		if e != nil {
			return e
		}
		return refused
	})
	if !errors.Is(e, refused) {
		t.Fatal("caller rollback failed")
	}
	if n := before(); n != 0 {
		t.Fatal("ticket consumed on refusal")
	}
	// Both transactions attempt the same token. The second can proceed only after
	// the first commits, precisely as with a simultaneous Fastify redeemer.
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	locked := make(chan struct{})
	out := make(chan error, 2)
	go func() {
		out <- redeem(tk.Token, clock, func(ctx context.Context, tx pgx.Tx, n uuid.UUID) error {
			close(locked)
			select {
			case <-gate:
			case <-ctx.Done():
				return ctx.Err()
			}
			return checkID(ctx, tx, n)
		})
	}()
	select {
	case <-locked:
	case <-ctx.Done():
		t.Fatal("first redeemer did not lock ticket")
	}
	pidCh := make(chan uint32, 1)
	go func() {
		out <- pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
			pidCh <- tx.Conn().PgConn().PID()
			_, e := Claim(ctx, tx, tk.Token, clock, checkID)
			return e
		})
	}()
	var pid uint32
	select {
	case pid = <-pidCh:
	case <-ctx.Done():
		t.Fatal("second transaction not started")
	}
	for {
		var waiting bool
		e := db.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE pid=$1 AND wait_event_type='Lock')", pid).Scan(&waiting)
		if e != nil {
			t.Fatal("observe row lock", e)
		}
		if waiting {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("no database lock wait observed")
		case <-time.After(10 * time.Millisecond):
		}
	}
	release()
	ok, used := 0, 0
	for range 2 {
		switch e := <-out; {
		case e == nil:
			ok++
		case errors.Is(e, ErrConsumed):
			used++
		default:
			t.Fatalf("redeem: %v", e)
		}
	}
	if ok != 1 || used != 1 || before() != 1 {
		t.Fatal("ticket claimed more or less than once")
	}
	if e := redeem(tk.Token, kernel.FixedClock(tk.ExpiresAt), checkID); !errors.Is(e, ErrConsumed) {
		t.Fatal("consumed ticket lost precedence over expiry")
	}
	tk = newTicket(true)
	if _, err = db.Exec(ctx, "UPDATE nodes SET deleted_at=now() WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	if e := redeem(tk.Token, clock, checkID); !errors.Is(e, ErrNotFound) {
		t.Fatal("deleted node was available")
	}
}
