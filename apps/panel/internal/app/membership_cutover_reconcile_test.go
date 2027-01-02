package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/mtls"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users/orphan"
)

func TestCutoverReconcilesAgedRevocationAndRereadsActiveGrant(t *testing.T) {
	dsn := os.Getenv("ICESLAB_CUTOVER_RECONCILE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires fresh loopback iceslab_poll_loss_test via ICESLAB_CUTOVER_RECONCILE_TEST_DATABASE_URL")
	}
	t.Setenv("ICESLAB_POLL_LOSS_TEST_DATABASE_URL", dsn)
	dsn = pollFixtureDSN(t) + "?sslmode=disable"
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	pre, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal("open cutover fixture")
	}
	var fresh bool
	err = pre.QueryRow(t.Context(), `SELECT current_database()='iceslab_poll_loss_test'
		AND to_regclass('public.users') IS NULL AND to_regclass('panel.river_job') IS NULL`).Scan(&fresh)
	pre.Close()
	if err != nil || !fresh {
		t.Fatal("expected a fresh cutover database")
	}
	if err := schema.BootstrapStand(t.Context(), dsn, os.DirFS("../../db/migrations"), logger); err != nil {
		t.Fatal(err)
	}
	ctx, pool, revoked, node, server, _ := newPollFixture(t)
	restored, active, recent, omitted := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	group, profile, binding, host := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	t.Cleanup(func() {
		clean, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(clean, "DELETE FROM profile_node_bindings WHERE id=$1", binding); err != nil {
			t.Error(err)
		}
	})
	type command struct {
		UserID   uuid.UUID `json:"userId"`
		Revision int64     `json:"revision"`
		Add      *struct {
			InboundIDs []string `json:"inboundIds"`
		} `json:"add"`
	}
	type observation struct {
		command
		ack bool
	}
	commands := make(chan observation, 4)
	recovered := make(chan struct{})
	var rosterMu sync.Mutex
	roster := map[uuid.UUID][]string{revoked: {binding.String()}, restored: {binding.String()}}
	agent := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var cmd command
		if r.Method != http.MethodPost || r.URL.Path != "/reconcileUser" || r.TLS == nil || len(r.TLS.VerifiedChains) == 0 ||
			json.NewDecoder(r.Body).Decode(&cmd) != nil || cmd.Revision <= 0 {
			t.Error("invalid reconciliation attempt")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var ack bool
		select {
		case <-recovered:
			ack = true
		default:
		}
		select {
		case commands <- observation{command: cmd, ack: ack}:
		default:
			t.Error("unexpected extra attempt")
		}
		if !ack {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		rosterMu.Lock()
		if cmd.Add == nil {
			delete(roster, cmd.UserID)
		} else {
			roster[cmd.UserID] = cmd.Add.InboundIDs
		}
		rosterMu.Unlock()
		// This receipt covers the in-memory fixture roster only.
		w.Header().Set("X-IceSlab-AWG-Check", "1")
		if err := json.NewEncoder(w).Encode(map[string]any{"ok": true, "userId": cmd.UserID, "revision": cmd.Revision}); err != nil {
			t.Error("could not send synthetic ACK")
		}
	}))
	agent.TLS, err = mtls.Server(server.CertFile, server.KeyFile, server.CAFile)
	if err != nil {
		t.Fatal(err)
	}
	agent.StartTLS()
	defer agent.Close()
	insertPollFixture(t, ctx, pool, revoked, fleet.PollNode{ID: node, Address: agent.Listener.Addr().String()})
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE nodes SET status='online',last_inbound_sync_at=now() WHERE id=$1", node)
	exec("UPDATE users SET status='disabled',updated_at=now()-interval '72 hours' WHERE id=$1", revoked)
	for _, id := range []uuid.UUID{restored, active, recent, omitted} {
		exec(`INSERT INTO users(id,short_id,username,status,subscription_token,hysteria_password,
			amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at)
			VALUES($1,$2,$3,'disabled',$3,'fixture','fixture','fixture','fixture',$1,now()-interval '72 hours')`, id, id.String()[:8], id.String())
	}
	exec("UPDATE users SET status='active' WHERE id=$1", active)
	exec("UPDATE users SET updated_at=now()-interval '1 hour' WHERE id=$1", recent)
	exec("INSERT INTO groups(id,name,updated_at) VALUES($1,'cutover-fixture',now())", group)
	exec("INSERT INTO profiles(id,name,protocol,config) VALUES($1,'cutover-fixture','xray','{}')", profile)
	exec("INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,443,'tcp')", binding, profile, node)
	exec("INSERT INTO hosts(id,binding_id,updated_at) VALUES($1,$2,now())", host, binding)
	exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", group, profile)
	exec("INSERT INTO group_members(group_id,user_id) VALUES($1,$2),($1,$3)", group, restored, active)

	cutoverID := uuid.New()
	ids := []uuid.UUID{revoked, restored, active, recent, uuid.New()}
	producer, err := membership.NewQueue(pool, logger)
	if err != nil {
		t.Fatal(err)
	}
	count := func(t *testing.T, sql string, want int, args ...any) {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil || n != want {
			t.Fatalf("fixture count=%d, want %d (err=%v)", n, want, err)
		}
	}
	const parentCount = `SELECT count(*) FROM panel.river_job WHERE kind='membership_reconcile'`
	const receiptCount = `SELECT count(*) FROM panel.cutover_reconcile_receipts WHERE cutover_id=$1`
	injected := errors.New("synthetic second insert failure")
	attempts := 0
	result, err := orphan.ReconcileCutover(ctx, pool, cutoverID, ids, func(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
		attempts++
		if attempts == 2 {
			return injected
		}
		return producer.EnqueueMembership(ctx, tx, id)
	})
	if !errors.Is(err, injected) || result != (orphan.CutoverResult{}) {
		t.Fatalf("failed transaction exposed a committed result: %+v, %v", result, err)
	}
	count(t, parentCount, 0)
	count(t, receiptCount, 0, cutoverID)
	checkBatch := func(t *testing.T, producer *membership.Queue, want orphan.CutoverResult) {
		t.Helper()
		if got, err := orphan.ReconcileCutover(ctx, pool, cutoverID, ids, producer.EnqueueMembership); err != nil || got != want {
			t.Fatalf("cutover result=%+v, want %+v (err=%v)", got, want, err)
		}
	}
	checkBatch(t, producer, orphan.CutoverResult{Queued: 2, Skipped: 3})
	checkBatch(t, producer, orphan.CutoverResult{AlreadyQueued: 2, Skipped: 3})
	count(t, parentCount, 2)
	count(t, receiptCount, 2, cutoverID)

	// Model a committed reactivation after submitting the cutover batch.
	// Keep the original job as the only producer of this delivery.
	exec("UPDATE users SET status='active',updated_at=now() WHERE id=$1", restored)
	workerCtx, stopWorker := context.WithCancel(ctx)
	workerDone := make(chan error, 1)
	go func() { workerDone <- membership.Run(workerCtx, pool, logger) }()
	defer func() {
		stopWorker()
		select {
		case err := <-workerDone:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(16 * time.Second):
			t.Error("membership worker did not stop")
		}
	}()
	readAttempts := func(t *testing.T, checkCtx context.Context, wantACK bool) map[uuid.UUID]int64 {
		t.Helper()
		seen := map[uuid.UUID]int64{}
		for range 2 {
			select {
			case cmd := <-commands:
				if seen[cmd.UserID] != 0 || cmd.ack != wantACK {
					t.Fatal("duplicate delivery or unexpected synthetic response")
				}
				seen[cmd.UserID] = cmd.Revision
				switch cmd.UserID {
				case revoked:
					if cmd.Add != nil {
						t.Fatal("revoked subscriber was granted access")
					}
				case restored:
					if cmd.Add == nil || len(cmd.Add.InboundIDs) != 1 || cmd.Add.InboundIDs[0] != binding.String() {
						t.Fatal("reactivated subscriber did not retain its current binding")
					}
				default:
					t.Fatal("cutover worker reconciled an ineligible or unlisted subscriber")
				}
			case <-checkCtx.Done():
				t.Fatal("cutover worker did not attempt both reconciliations")
			}
		}
		return seen
	}
	type delivery struct {
		UserID   uuid.UUID
		JobID    int64
		Revision int64
		Action   string
	}
	waitDeliveries := func(t *testing.T, checkCtx context.Context, state, output string) map[uuid.UUID]delivery {
		t.Helper()
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			rows, err := pool.Query(checkCtx, `SELECT (args->>'userId')::uuid,id,
				(metadata#>>'{output,revision}')::bigint,COALESCE(metadata#>>'{output,action}','')
				FROM panel.river_job WHERE kind='membership_node'
				AND state=$1 AND metadata#>>'{output,state}'=$2`, state, output)
			if err != nil {
				t.Fatal(err)
			}
			matches, err := pgx.CollectRows(rows, pgx.RowToStructByPos[delivery])
			if err != nil {
				t.Fatal(err)
			}
			if len(matches) == 2 {
				return map[uuid.UUID]delivery{matches[0].UserID: matches[0], matches[1].UserID: matches[1]}
			}
			select {
			case <-ticker.C:
			case <-checkCtx.Done():
				t.Fatalf("did not persist both deliveries with state=%s output=%s", state, output)
			}
		}
	}
	checkCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	first := readAttempts(t, checkCtx, false)
	pending := waitDeliveries(t, checkCtx, "scheduled", "agent-unconfirmed")
	for id, revision := range first {
		if pending[id].Revision != revision {
			t.Fatal("pending delivery did not retain its attempted revision")
		}
	}
	count(t, `SELECT count(*) FROM panel.river_job WHERE kind='membership_reconcile' AND state='completed'`, 2)
	exec(`DELETE FROM panel.river_job WHERE kind='membership_reconcile' AND state='completed'`)
	restarted, err := membership.NewQueue(pool, logger)
	if err != nil {
		t.Fatal(err)
	}
	wantReplay := orphan.CutoverResult{AlreadyQueued: 1, Skipped: 4}
	checkBatch(t, restarted, wantReplay)
	count(t, parentCount, 0)
	count(t, receiptCount, 2, cutoverID)

	t.Run("recovers after 503 and completes the original deliveries", func(t *testing.T) {
		close(recovered)
		recoveryCtx, cancel := context.WithTimeout(ctx, 40*time.Second)
		defer cancel()
		retried := readAttempts(t, recoveryCtx, true)
		completed := waitDeliveries(t, recoveryCtx, "completed", "acknowledged")
		for id, action := range map[uuid.UUID]string{revoked: "remove", restored: "add"} {
			job := completed[id]
			if job.JobID != pending[id].JobID || job.Revision != retried[id] || job.Revision <= first[id] || job.Action != action {
				t.Fatalf("original job did not complete with a fresh synthetic ACK for %s", action)
			}
		}
		rosterMu.Lock()
		_, revokedPresent := roster[revoked]
		grant := roster[restored]
		rosterMu.Unlock()
		if revokedPresent || len(grant) != 1 || grant[0] != binding.String() {
			t.Fatal("synthetic roster did not remove the revoked user and preserve the active grant")
		}

		checkBatch(t, restarted, wantReplay)
		count(t, parentCount, 0)
		count(t, receiptCount, 2, cutoverID)
		count(t, `SELECT count(*) FROM panel.river_job WHERE kind IN ('membership_node','membership_node_after')`, 2)
		select {
		case <-commands:
			t.Fatal("unexpected extra delivery after synthetic ACK")
		default:
		}
	})
}
