package parity_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	provision "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
)

// membership.Run owns its River client. Observe only the worker's state
// transitions, not the administrative client's successful database write.
// River v0.51.2 producer.go emits these records after updating p.paused.
// No message, job payload or other attributes are persisted or printed.
type noAdsQueueObserver struct{ paused, resumed chan struct{} }

func (o noAdsQueueObserver) Enabled(_ context.Context, level slog.Level) bool {
	return level == slog.LevelDebug
}
func (o noAdsQueueObserver) WithAttrs([]slog.Attr) slog.Handler { return o }
func (o noAdsQueueObserver) WithGroup(string) slog.Handler      { return o }
func (o noAdsQueueObserver) Handle(_ context.Context, r slog.Record) error {
	var ch chan struct{}
	switch {
	case strings.HasSuffix(r.Message, ": Paused"):
		ch = o.paused
	case strings.HasSuffix(r.Message, ": Resumed"):
		ch = o.resumed
	default:
		return nil
	}
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "queue" && a.Value.String() == "memberships_entry_roster" {
			select {
			case ch <- struct{}{}:
			default:
			}
			return false
		}
		return true
	})
	return nil
}

// QueuePause affects only this fresh PostgreSQL fixture. Neither the
// membership retry job nor its scheduled_at is changed by the test.
func (o noAdsQueueObserver) pause(t *testing.T, f productAccessOperator) func() {
	t.Helper()
	const queue = "memberships_entry_roster"
	client, err := river.NewClient(riverpgxv5.New(f.pool), &river.Config{Schema: "panel", Logger: slog.New(slog.DiscardHandler)})
	if err != nil || client.QueuePause(f.ctx, queue, nil) != nil {
		t.Fatal("pause roster recovery")
	}
	resumed := false
	resume := func() {
		t.Helper()
		if resumed {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if client.QueueResume(ctx, queue, nil) != nil {
			t.Error("resume roster recovery")
			return
		}
		resumed = true
		select {
		case <-o.resumed:
		case <-ctx.Done():
			t.Error("roster worker did not resume")
		}
	}
	select {
	case <-o.paused:
		return resume
	case <-time.After(5 * time.Second):
		resume()
		t.Fatal("roster worker did not pause")
	}
	return nil
}

// Use River for every change to the live entry. Only the unrelated product
// binding and two exit agents have synthetic receipts in this fixture.
func checkNoAdsQueue(t *testing.T, f productAccessOperator, x productAccessFixture, exits []uuid.UUID, dir string, issued map[string]string, route uuid.UUID, edit func([]uuid.UUID), setACL func(bool), read func(bool) (*wire.EntryDrawing, map[string]string)) {
	t.Helper()
	root := validateE4BridgeDir(t, dir)
	files, err := os.ReadDir(root)
	resolved, e := filepath.EvalSymlinks(root)
	if e != nil || resolved != root || err != nil || len(files) != 1 || files[0].Name() != "tmp" || !files[0].IsDir() {
		t.Fatal("invalid queue bridge")
	}
	path := func(name string) string { return filepath.Join(root, name) }
	signal := func(name string) { writeE4BridgeMarker(t, path(name)) }
	phase := func(name string) { t.Helper(); signal(name); waitE4BridgeMarker(t, path(name+".checked")) }
	ca, k, caPEM, _ := jobCert(t, nil, nil, 1, 0)
	_, _, cert, key := jobCert(t, ca, k, 2, x509.ExtKeyUsageServerAuth)
	_, _, client, priv := jobCert(t, ca, k, 3, x509.ExtKeyUsageClientAuth)
	for name, value := range map[string][]byte{"ca.crt": caPEM, "client.crt": client, "server.crt": cert, "server.key": key} {
		writeE4BridgeFile(t, path(name), string(value))
	}
	if _, err := f.pool.Exec(f.ctx, `INSERT INTO keygen_ca(id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem) VALUES(1,$1,'fixture',$2,$3)`, string(caPEM), string(client), string(priv)); err != nil {
		t.Fatal("queue authority")
	}
	defer f.exec("DELETE FROM keygen_ca WHERE id=1 AND cert_pem=$1", string(caPEM))
	var second uuid.UUID
	if f.pool.QueryRow(f.ctx, "SELECT node_id FROM profile_node_bindings WHERE id=$1", x.bindingB).Scan(&second) != nil {
		t.Fatal("independent binding")
	}
	for _, id := range []uuid.UUID{exits[0], exits[1], second} {
		a := jobAgent(t, ca, cert, key, func(w http.ResponseWriter, r *http.Request) {
			if id == second {
				switch r.URL.Path {
				case "/entryRosterEpoch":
					_ = json.NewEncoder(w).Encode(map[string]any{"epoch": strings.Repeat("a", 64), "owned": false})
					return
				case "/applyInbounds":
					var req wire.ApplyInboundsRequest
					if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Inbounds) != 1 || req.Inbounds[0].ID != x.bindingB.String() {
						t.Error("wrong independent node push")
						w.WriteHeader(400)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "applied": 1, "skipped": 0})
					return
				case "/addUsers":
					var req wire.AddUsersRequest
					if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Users) != 2 {
						t.Error("wrong independent node roster")
						w.WriteHeader(400)
						return
					}
					want := map[string]bool{x.userA.String(): true, x.userB.String(): true}
					var results []map[string]any
					for _, u := range req.Users {
						if !want[u.UserID] || u.InboundIDs == nil || len(*u.InboundIDs) != 1 || (*u.InboundIDs)[0] != x.bindingB.String() {
							t.Error("wrong independent node grant")
							w.WriteHeader(400)
							return
						}
						delete(want, u.UserID)
						results = append(results, map[string]any{"userId": u.UserID, "ok": true})
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
					return
				}
			}
			var cmd entryJobCommand
			valid := json.NewDecoder(r.Body).Decode(&cmd) == nil
			if r.URL.Path != "/reconcileUser" || !valid || (cmd.Add != nil) != (id == second) {
				t.Errorf("unexpected auxiliary membership second %t add %t decoded %t reconcile %t roster %t push %t", id == second, cmd.Add != nil, valid, r.URL.Path == "/reconcileUser", r.URL.Path == "/entryRosterEpoch", strings.HasPrefix(r.URL.Path, "/applyInbounds"))
				w.WriteHeader(400)
				return
			}
			w.Header().Set("X-IceSlab-AWG-Check", "1")
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "userId": cmd.UserID, "revision": cmd.Revision})
		})
		defer a.Close()
		f.exec("UPDATE nodes SET address=$1 WHERE id=$2", a.Listener.Addr().String(), id)
	}
	relay, addr := startE4PersonalRelay(t, path("agent.sock"))
	defer relay.close()
	f.exec("UPDATE nodes SET address=$1 WHERE id=$2", addr, x.node)
	// The panel has now installed the loopback management addresses. Read
	// the current base, including the two exit targets, after these edits.
	var push wire.ApplyInboundsRequest
	if pgx.BeginTxFunc(f.ctx, f.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		req, err := provision.InboundRequest(f.ctx, tx, x.node, time.Now())
		if err != nil || req == nil || req.Chain == nil || len(req.Inbounds) != 1 {
			return fmt.Errorf("queue snapshot")
		}
		push = *req
		return nil
	}) != nil {
		t.Fatal("current queue base")
	}
	raw, err := json.Marshal(struct {
		Issued   map[string]string
		Password string
	}{issued, push.Chain.SocksPassword})
	if err != nil {
		t.Fatal("queue clients")
	}
	writeE4BridgeFile(t, path("clients"), string(raw))
	signal("setup")
	waitE4BridgeMarker(t, path("ready"))
	waitE4BridgeMarker(t, path("listening"))
	resolver, err := os.ReadFile(path("dns"))
	if err != nil || !json.Valid(resolver) {
		t.Fatal("queue resolver")
	}
	release := holdNoAdsFanout(t, f)
	defer release()
	first := enqueueNoAdsDNS(t, f, x, resolver)
	worker, stop := context.WithCancel(f.ctx)
	done := make(chan error, 1)
	overlap := os.Getenv("ICESLAB_NO_ADS_RECOVERY") == "1"
	observer := noAdsQueueObserver{make(chan struct{}, 1), make(chan struct{}, 1)}
	logger := slog.New(observer)
	outage := os.Getenv("ICESLAB_NO_ADS_OUTAGE") == "1"
	go func() { done <- membership.Run(worker, f.pool, logger) }()
	defer func() {
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Error("queue worker failed")
			}
		case <-time.After(16 * time.Second):
			t.Error("queue worker shutdown")
		}
	}()
	wait := func(label, sql string, args ...any) {
		t.Helper()
		budget := 20 * time.Second
		if label == "roster recovery" {
			budget = 48 * time.Second
		}
		if label == "before retry" {
			budget = 65 * time.Second
		}
		ctx, cancel := context.WithTimeout(f.ctx, budget)
		defer cancel()
		for {
			var ok bool
			if f.pool.QueryRow(ctx, sql, args...).Scan(&ok) != nil || ctx.Err() != nil {
				var state, reason string
				var attempt int
				_ = f.pool.QueryRow(f.ctx, `SELECT j.state::text,j.attempt,coalesce(n.last_inbound_sync_error->>'code','none') FROM panel.river_job j, nodes n WHERE j.id=$1 AND n.id=$2`, first.job, x.node).Scan(&state, &attempt, &reason)
				t.Logf("first inbound state %s attempt %d reason %s", state, attempt, reason)
				var pending, scheduled, failed int
				_ = f.pool.QueryRow(f.ctx, `SELECT count(*) FILTER(WHERE state!='completed'),count(*) FILTER(WHERE state='scheduled'),count(*) FILTER(WHERE state IN ('retryable','discarded')) FROM panel.river_job WHERE queue='memberships'`).Scan(&pending, &scheduled, &failed)
				var direct, entry, exit, probe int
				_ = f.pool.QueryRow(f.ctx, `SELECT count(*) FILTER (WHERE args->>'nodeId'=$1 AND state!='completed'),count(*) FILTER(WHERE args->>'nodeId'=$2 AND state!='completed'),count(*) FILTER(WHERE args->>'nodeId' IN ($3,$4) AND state!='completed'), count(*) FILTER(WHERE kind='membership_entry_roster_probe' AND state='completed') FROM panel.river_job`, second.String(), x.node.String(), exits[0].String(), exits[1].String()).Scan(&direct, &entry, &exit, &probe)
				var withdrawals, acks, snoozed int
				_ = f.pool.QueryRow(f.ctx, `SELECT count(*) FILTER(WHERE metadata#>>'{output,action}'='remove'),count(*) FILTER(WHERE metadata#>>'{output,state}'='acknowledged'),count(*) FILTER(WHERE (metadata->>'snoozes')::int>0) FROM panel.river_job WHERE args->>'nodeId'=$1`, x.node.String()).Scan(&withdrawals, &acks, &snoozed)
				t.Fatalf("queue timeout %s pending %d scheduled %d failed %d direct %d entry %d exit %d probe %d removed %d ack %d delayed %d", label, pending, scheduled, failed, direct, entry, exit, probe, withdrawals, acks, snoozed)
			}
			if ok {
				return
			}
			if label == "before retry" {
				time.Sleep(400 * time.Millisecond)
			} else {
				time.Sleep(40 * time.Millisecond)
			}
		}
	}
	first.checkInitial(t, f, x, root, wait)
	read(false)
	phase("fresh")
	// Let RunOnStart see the unowned entry, then serialize the initial
	// fanout and recovery so the recorded order is deterministic.
	wait("startup probe", `SELECT EXISTS(SELECT FROM panel.river_job WHERE kind='membership_entry_roster_probe' AND args->>'nodeId'=$1 AND state='completed')`, x.node.String())
	resume := observer.pause(t, f)
	defer resume()
	waitRestore := func() {
		t.Helper()
		wait("roster recovery", `SELECT count(*)=2 AND count(DISTINCT j.args->>'userId')=2
 AND bool_and(j.state='completed' AND j.metadata#>>'{output,state}'='acknowledged'
 AND j.metadata#>>'{output,action}'='add' AND j.args->>'userId' IN ($2,$3)
 AND j.args->>'epoch'=e.epoch)
 FROM panel.river_job j JOIN panel.entry_roster_epochs e ON e.node_id=$1
 WHERE j.kind='membership_entry_restore' AND j.queue='memberships_entry_roster' AND j.args->>'nodeId'=e.node_id::text`, x.node, x.userA.String(), x.userB.String())
	}
	// Freeze the baseline. A retry must follow exactly one rejected
	// command for A, then exactly one scoped removal for that same user.
	ledger := func() string {
		t.Helper()
		p, err := os.ReadFile(path("received"))
		if err != nil || len(p) > 65536 {
			t.Fatal("agent observation missing")
		}
		return string(p)
	}
	var observed string
	var prior int64
	change := func(label string, granted bool, apply func(), fail bool) {
		t.Helper()
		var mark int64
		if f.pool.QueryRow(f.ctx, "SELECT max(id) FROM panel.river_job").Scan(&mark) != nil {
			t.Fatal("queue watermark")
		}
		if fail {
			writeE4BridgeFile(t, path("refuse"), x.userA.String())
		}
		cut := outage && label == "revoked"
		var refused int
		if cut {
			// Exercise retries of this exact edit in isolation. Recovery of the
			// interrupted generation has its own jobs, tested by --queue-recovery.
			restartProbe := observer.pause(t, f)
			defer restartProbe()
			if os.Getenv("ICESLAB_NO_ADS_STALL") == "1" {
				signal("stall")
				waitE4BridgeMarker(t, path("held"))
			}
			refused = relay.setOffline(true)
			defer relay.setOffline(false)
		}
		apply()
		drawing, _ := read(granted)
		digest, err := wire.EntryDrawingDigest(*drawing)
		if err != nil {
			t.Fatal("queue digest")
		}
		args := []any{mark, x.userA.String(), x.node.String()}
		const child = ` FROM panel.river_job WHERE id>$1 AND kind='membership_node' AND queue='memberships' AND args->>'userId'=$2 AND args->>'nodeId'=$3`
		const rev = `(metadata#>>'{output,revision}')::bigint`
		var retry int64
		var due time.Time
		if cut {
			if os.Getenv("ICESLAB_NO_ADS_STALL") == "1" {
				waitE4BridgeMarker(t, path("restarted"))
			}
			retry, due, prior = checkNoAdsOutage(t, f, relay, refused, prior, child, args, wait, phase, ledger, observed)
		}
		if fail {
			wait("withdrawal", "SELECT EXISTS(SELECT 1"+child+` AND state='scheduled' AND metadata#>>'{output,state}'='awaiting-preparation' AND metadata#>>'{output,action}'='remove' AND metadata#>>'{output,awaiting}'='needs-cascade-push')`, args...)
			var withdrawal int64
			if f.pool.QueryRow(f.ctx, "SELECT id,scheduled_at,"+rev+child+" AND scheduled_at BETWEEN clock_timestamp()+interval '30 seconds' AND clock_timestamp()+interval '61 seconds'", args...).Scan(&retry, &due, &withdrawal) != nil || withdrawal <= prior {
				t.Fatal("missing scoped withdrawal")
			}
			logs := ledger()
			var refusedUser string
			var refusedRevision int64
			if n, e := fmt.Sscanf(strings.TrimPrefix(logs, observed), "%s %d", &refusedUser, &refusedRevision); e != nil || n != 2 || refusedUser != x.userA.String() || refusedRevision <= prior || refusedRevision >= withdrawal {
				t.Fatal("unexpected refused membership revision")
			}
			observed += fmt.Sprintf("%s %d true /reconcileEntryUserWatchedProfiled %s\n%s %d false /reconcileUser \n", x.userA, refusedRevision, digest, x.userA, withdrawal)
			if logs != observed {
				t.Fatal("wrong withdrawal sequence")
			}
			prior = withdrawal
			phase("pending")
			if overlap {
				resume()
				// The periodic recovery is independent of the snoozed change. It
				// must use the latest scoped drawing, never the preceding grant.
				waitRestore()
				actual := ledger()
				if !strings.HasPrefix(actual, observed) {
					t.Fatal("changed queue history")
				}
				prior = checkNoAdsRestores(t, f, x, drawing, strings.TrimPrefix(actual, observed), withdrawal)
				observed = actual
			}
			// No writes to the queue: check again shortly before the real retry.
			wait("before retry", `SELECT EXISTS(SELECT FROM panel.river_job WHERE id=$1 AND state='scheduled' AND scheduled_at=$2 AND clock_timestamp() BETWEEN scheduled_at-interval '10 seconds' AND scheduled_at-interval '5 seconds')`, retry, due)
			if ledger() != observed {
				t.Fatal("unexpected delivery before late check")
			}
			phase("pending-late")
			if ledger() != observed {
				t.Fatal("unexpected admission during retry wait")
			}
		}
		wait(label, "SELECT EXISTS(SELECT 1"+child+` AND state='completed' AND metadata#>>'{output,state}'='acknowledged' AND metadata#>>'{output,action}'='add')`, args...)
		var id, revision int64
		var actual string
		if f.pool.QueryRow(f.ctx, "SELECT id,"+rev+",metadata#>>'{output,drawingDigest}'"+child, args...).Scan(&id, &revision, &actual) != nil || revision <= prior || actual != digest || (fail || cut) && retry != id {
			t.Fatalf("wrong queue revision or receipt %s", label)
		}
		if fail || cut {
			var onTime bool
			if f.pool.QueryRow(f.ctx, `SELECT attempted_at >= $2::timestamptz-interval '1 second' AND finalized_at >= attempted_at AND (metadata->>'snoozes')::int>0 FROM panel.river_job WHERE id=$1`, id, due).Scan(&onTime) != nil || !onTime {
				t.Fatal("unexpected retry time")
			}
		}
		var exact bool
		if f.pool.QueryRow(f.ctx, `SELECT (SELECT count(*)=1 AND bool_and(state='completed' AND args->>'userId'=$2 AND id<$4) FROM panel.river_job WHERE id>$1 AND queue='memberships' AND kind='membership_reconcile')
 AND (SELECT count(*)=1 FROM panel.river_job WHERE id>$1 AND queue='memberships' AND kind='membership_node' AND args->>'nodeId'=$3)`, mark, x.userA.String(), x.node.String(), id).Scan(&exact) != nil || !exact {
			t.Fatal("ambiguous membership fanout")
		}
		endpoint := "/reconcileEntryUserProfiled"
		if granted {
			endpoint = "/reconcileEntryUserWatchedProfiled"
		}
		observed += fmt.Sprintf("%s %d false %s %s\n", x.userA, revision, endpoint, digest)
		if ledger() != observed {
			t.Fatalf("receipt missing at agent stage %s commands %d watched %t", label, strings.Count(strings.TrimPrefix(ledger(), strings.TrimSuffix(observed, fmt.Sprintf("%s %d false %s %s\n", x.userA, revision, endpoint, digest))), "\n"), strings.Contains(ledger(), "Watched"))
		}
		prior = revision
		phase(label)
	}
	// Hold only the old fanout. Two fresh operator changes must run on
	// the worker before any backlog can install a versioned drawing.
	change("first-cut", false, func() { setACL(true) }, false)
	change("first-back", false, func() { setACL(false) }, false)
	release()
	// Drain all older edits and any startup recovery before taking a watermark.
	wait("baseline", `SELECT NOT EXISTS(SELECT FROM panel.river_job WHERE (queue='memberships' OR (queue='memberships_entry_roster' AND state='running')) AND state!='completed')
 AND EXISTS(SELECT FROM panel.river_job WHERE kind='membership_entry_roster_probe' AND args->>'nodeId'=$1)
 AND (SELECT count(DISTINCT args->>'userId') FROM panel.river_job WHERE kind='membership_node' AND args->>'nodeId'=$1 AND metadata#>>'{output,state}'='acknowledged')=2`, x.node.String())
	if !overlap {
		resume()
		waitRestore()
	}
	phase("initial")
	observed = ledger()
	if !overlap {
		base, _ := read(false)
		prior = checkNoAdsRestores(t, f, x, base, observed, 0)
	}
	change("granted", true, func() { edit([]uuid.UUID{route}) }, false)
	change("restricted", true, func() { setACL(true) }, !outage)
	revoke := func() { change("revoked", false, func() { edit([]uuid.UUID{}) }, false) }
	if os.Getenv("ICESLAB_NO_ADS_PEAK") == "1" {
		checkQueueRecoveryAfterPeak(t, f, x, issued, revoke)
	} else {
		revoke()
	}
	change("final", false, func() { setACL(false) }, false)
	// Once versioned grants own the entry, an ordinary full sync must
	// stop before replacing the live drawing, even for a valid DNS edit.
	var updated map[string]any
	if json.Unmarshal(resolver, &updated) != nil {
		t.Fatal("invalid test resolver")
	}
	updated["disableCache"] = false
	changed, err := json.Marshal(updated)
	if err != nil {
		t.Fatal("updated DNS")
	}
	blocked := enqueueNoAdsDNS(t, f, x, changed)
	wait("owned", `SELECT n.desired_revision=$3 AND n.applied_revision=$4 AND n.last_inbound_sync_at=$5 AND n.last_inbound_sync_error->>'code'='entry-owned' AND j.state IN ('retryable','available','scheduled') AND j.attempt>0
 FROM nodes n JOIN panel.river_job j ON j.args->>'nodeId'=n.id::text WHERE n.id=$1 AND j.id=$2`, x.node, blocked.job, blocked.requested, first.requested, blocked.sync)
	phase("owned")
	if ledger() != observed {
		t.Fatal("unexpected late delivery")
	}
	signal("done")
}
