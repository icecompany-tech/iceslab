package parity_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// checkHostSelectionEditOrder is called by the host-selection PG stand. The
// edit must acquire its catalog row before taking the squad row lock: otherwise
// an operator holding the catalog row cannot inspect the squad lock order.
func checkHostSelectionEditOrder(t *testing.T, f productAccessOperator, x hostSelectionFixture) {
	t.Helper()
	for _, target := range []struct {
		name  string
		table string
		id    uuid.UUID
	}{
		{name: "profile", table: "profiles", id: x.profiles[0]},
		{name: "host", table: "hosts", id: x.hosts[0].id},
	} {
		t.Run(target.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
			defer cancel()
			tx, err := f.pool.BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatal("begin lock-order probe")
			}
			defer func() { _ = tx.Rollback(context.Background()) }()

			var backendPID int
			if err := tx.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&backendPID); err != nil {
				t.Fatal("read lock-holder backend pid")
			}
			var locked uuid.UUID
			if err := tx.QueryRow(ctx, "SELECT id FROM "+target.table+" WHERE id=$1 FOR UPDATE", target.id).Scan(&locked); err != nil {
				t.Fatal("lock target catalog row")
			}
			if locked != target.id {
				t.Fatal("lock-order probe selected the wrong catalog row")
			}

			result := make(chan hostSelectionEditResult, 1)
			go runHostSelectionEdit(ctx, f, x, result)
			if !waitForHostSelectionBlock(ctx, f, backendPID) {
				_ = tx.Rollback(context.Background())
				select {
				case <-result:
				case <-time.After(time.Second):
				}
				t.Fatal("squad edit did not block on the held catalog row")
			}

			if err := tx.QueryRow(ctx, "SELECT id FROM groups WHERE id=$1 FOR UPDATE NOWAIT", x.squads[0]).Scan(&locked); err != nil {
				_ = tx.Rollback(context.Background())
				waitHostSelectionEditResult(t, result)
				if isLockNotAvailable(err) {
					t.Fatal("squad row was locked before the catalog row: lock order regression")
				}
				t.Fatal("probe squad NOWAIT failed")
			}
			if locked != x.squads[0] {
				t.Fatal("lock-order probe selected the wrong squad row")
			}
			if err := tx.Rollback(context.Background()); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
				t.Fatal("release catalog row lock")
			}
			got := waitHostSelectionEditResult(t, result)
			if got.err != nil || got.status != http.StatusOK {
				t.Fatalf("squad edit after catalog lock release: HTTP %d err=%v", got.status, got.err)
			}
		})
	}
}

type hostSelectionEditResult struct {
	status int
	err    error
}

func runHostSelectionEdit(ctx context.Context, f productAccessOperator, x hostSelectionFixture, result chan<- hostSelectionEditResult) {
	payload, err := json.Marshal(map[string]any{
		"profileIds": []uuid.UUID{x.profiles[0], x.profiles[1]},
		"hostIds":    []uuid.UUID{x.hosts[0].id},
	})
	if err != nil {
		result <- hostSelectionEditResult{err: err}
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, f.origin+"/api/squads/"+x.squads[0].String(), bytes.NewReader(payload))
	if err != nil {
		result <- hostSelectionEditResult{err: err}
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", f.origin)
	resp, err := f.client.Do(req)
	if err != nil {
		result <- hostSelectionEditResult{err: err}
		return
	}
	defer resp.Body.Close()
	_, readErr := io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	result <- hostSelectionEditResult{status: resp.StatusCode, err: readErr}
}

func waitForHostSelectionBlock(ctx context.Context, f productAccessOperator, backendPID int) bool {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var blocked bool
		if err := f.pool.QueryRow(ctx, `SELECT EXISTS(
			SELECT 1 FROM pg_stat_activity
			WHERE datname=current_database() AND $1::int=ANY(pg_blocking_pids(pid)))`, backendPID).Scan(&blocked); err == nil && blocked {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
}

func waitHostSelectionEditResult(t *testing.T, result <-chan hostSelectionEditResult) hostSelectionEditResult {
	t.Helper()
	select {
	case got := <-result:
		return got
	case <-time.After(2 * time.Second):
		t.Fatal("squad edit did not finish after lock rollback")
		return hostSelectionEditResult{}
	}
}

func isLockNotAvailable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "55P03"
}
