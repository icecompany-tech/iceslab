package parity_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

// Hold the first policy read after the Serializable snapshot was acquired.
// A completed ReplaceMembership must invalidate that snapshot even though
// its advisory lock is already free when the reservation asks for it.
func checkDedicatedMembershipRace(t *testing.T, f productAccessOperator, x productAccessFixture, path string, reserve map[string]any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, 12*time.Second)
	defer cancel()
	other := uuid.New()
	f.exec("INSERT INTO groups(id,name,updated_at) VALUES($1,'dedicated-empty',now())", other)
	defer f.exec("DELETE FROM groups WHERE id=$1", other)
	queue, err := membership.NewQueue(f.pool, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal("create membership queue")
	}
	writer := users.NewMembershipWriter(f.pool, queue)
	applyDuringDedicatedRead(t, f, path, reserve, func(wait context.Context) bool {
		ids, moveErr := writer.ReplaceMembership(wait, x.userA, []uuid.UUID{other})
		return moveErr == nil && len(ids) == 1 && ids[0] == other
	})
	if _, err := writer.ReplaceMembership(ctx, x.userA, []uuid.UUID{x.group}); err != nil {
		t.Fatal("restore test membership")
	}
	// A first host restriction inserts a row without deleting any visible
	// grant. Editing hostIds alone must also invalidate a previous snapshot.
	var host uuid.UUID
	if err = f.pool.QueryRow(ctx, "SELECT id FROM hosts WHERE binding_id=$1", x.bindingB).Scan(&host); err != nil {
		t.Fatal("read independent host")
	}
	defer f.exec("DELETE FROM group_hosts WHERE group_id=$1 AND host_id=$2", x.group, host)
	applyDuringDedicatedRead(t, f, path, reserve, func(wait context.Context) bool {
		payload := strings.NewReader(`{"hostIds":["` + host.String() + `"]}`)
		req, err := http.NewRequestWithContext(wait, http.MethodPut, f.origin+"/api/squads/"+x.group.String(), payload)
		if err != nil {
			return false
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", f.origin)
		resp, err := f.client.Do(req)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	if status, _ := f.request(t, true, http.MethodPut, path, reserve, f.origin); status != http.StatusConflict {
		t.Fatalf("dedicated reservation with excluded host: HTTP %d", status)
	}
}

func applyDuringDedicatedRead(t *testing.T, f productAccessOperator, path string, reserve map[string]any, edit func(context.Context) bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal("open policy barrier")
	}
	var pid int
	if err = tx.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid); err == nil {
		_, err = tx.Exec(ctx, "LOCK TABLE panel.product_access_products IN ACCESS EXCLUSIVE MODE")
	}
	if err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal("hold dedicated policy read")
	}
	moved := make(chan bool, 1)
	go func() {
		wait, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		ok := waitForHostSelectionBlock(wait, f, pid)
		if ok {
			ok = edit(wait)
		}
		releaseErr := tx.Rollback(ctx)
		moved <- ok && releaseErr == nil
	}()
	status, _ := f.request(t, true, http.MethodPut, path, reserve, f.origin)
	if !<-moved {
		t.Fatal("grant change did not complete before the reservation resumed")
	}
	if status != http.StatusConflict {
		t.Fatalf("dedicated reservation after grant change: HTTP %d", status)
	}
}
