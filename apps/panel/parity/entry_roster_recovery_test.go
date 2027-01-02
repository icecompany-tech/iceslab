package parity_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type rosterProbeFixture struct {
	NodeID uuid.UUID `json:"nodeId"`
}

func (rosterProbeFixture) Kind() string { return "membership_entry_roster_probe" }

type rosterRestoreFixture struct {
	NodeID uuid.UUID `json:"nodeId"`
	UserID uuid.UUID `json:"userId"`
	Epoch  string    `json:"epoch"`
}

func (rosterRestoreFixture) Kind() string { return "membership_entry_restore" }

func TestEntryRosterPeriodicRecovery(t *testing.T) {
	dsn := os.Getenv("MEMBERSHIP_ROSTER_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set a dedicated loopback MEMBERSHIP_ROSTER_TEST_DATABASE_URL")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || !membershipJobsLoopback(cfg.ConnConfig.Host) {
		t.Fatal("test requires a dedicated loopback database")
	}
	for _, fallback := range cfg.ConnConfig.Fallbacks {
		if !membershipJobsLoopback(fallback.Host) {
			t.Fatal("test database fallbacks must be local")
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 95*time.Second)
	defer cancel()
	const app = "iceslab-entry-roster-fixture"
	cfg.ConnConfig.RuntimeParams["application_name"] = app
	cfg.ConnConfig.RuntimeParams["search_path"] = "public"
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("cannot open fixture database")
	}
	defer db.Close()

	guard, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal("cannot guard fixture database")
	}
	defer func() { _ = guard.Hijack().Close(context.Background()) }()
	var locked, empty bool
	if err := guard.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtextextended('iceslab.entry.roster.fixture',0))").Scan(&locked); err != nil || !locked {
		t.Fatal("fixture database already in use")
	}
	if err := guard.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM users)
		AND NOT EXISTS (SELECT 1 FROM nodes) AND NOT EXISTS (SELECT 1 FROM keygen_ca)
		AND NOT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname=current_database()
			AND backend_type='client backend' AND application_name IS DISTINCT FROM $1)`, app).Scan(&empty); err != nil || !empty {
		t.Fatal("expected an empty, unused fixture database")
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for range 2 {
		if err := membership.Migrate(ctx, db, logger); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM panel.river_job)
		AND NOT EXISTS (SELECT 1 FROM panel.entry_roster_epochs)`).Scan(&empty); err != nil || !empty {
		t.Fatal("expected an empty roster recovery queue and checkpoint table")
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatalf("roster fixture SQL: %v", err)
		}
	}
	entry, exit, cascade, pos, dir := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	binding, profile, squad := uuid.New(), uuid.New(), uuid.New()
	a, b, expired, disabled, noScope := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	people := []uuid.UUID{a, b, expired, disabled, noScope}
	objectName := "entry_roster_" + strings.ReplaceAll(entry.String(), "-", "")
	object := pgx.Identifier{"panel", objectName}.Sanitize()
	trigger := pgx.Identifier{objectName}.Sanitize()
	var triggerAdded bool
	triggerTable := "panel.entry_roster_epochs"
	defer func() {
		clean, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if triggerAdded {
			if _, err := db.Exec(clean, "DROP TRIGGER "+trigger+" ON "+triggerTable+"; DROP FUNCTION "+object+"()"); err != nil {
				t.Error("cannot remove synthetic commit trigger")
			}
		}
		for _, item := range []struct {
			q   string
			arg any
		}{
			{"DELETE FROM panel.river_job WHERE args->>'nodeId'=$1::text OR kind='membership_entry_roster_sweep'", entry},
			{"DELETE FROM panel.entry_roster_epochs WHERE node_id=$1", entry},
			{"DELETE FROM cascades WHERE id=$1", cascade},
			{"DELETE FROM profiles WHERE id=$1", profile},
			{"DELETE FROM groups WHERE id=$1", squad},
			{"DELETE FROM users WHERE id=ANY($1::uuid[])", people},
			{"DELETE FROM nodes WHERE id=ANY($1::uuid[])", []uuid.UUID{entry, exit}},
		} {
			if _, err := db.Exec(clean, item.q, item.arg); err != nil {
				t.Error("cannot clean roster fixture row")
			}
		}
		if _, err := db.Exec(clean, "DELETE FROM keygen_ca WHERE id=1"); err != nil {
			t.Error("cannot clean roster fixture CA")
		}
	}()

	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	stateDigest := strings.Repeat("c", 64)
	epoch := first
	var failGET, releaseOnPost bool
	owned := true
	probeCalls := 0
	received := map[uuid.UUID]int{}
	var mu sync.Mutex
	probeStarted, resumeProbe := make(chan struct{}), make(chan struct{})
	var gateFirst, releaseFirst sync.Once
	releaseProbe := func() { releaseFirst.Do(func() { close(resumeProbe) }) }
	ca, caKey, caPEM, _ := jobCert(t, nil, nil, 30, 0)
	_, _, serverPEM, serverKey := jobCert(t, ca, caKey, 31, x509.ExtKeyUsageServerAuth)
	_, _, clientPEM, clientKey := jobCert(t, ca, caKey, 32, x509.ExtKeyUsageClientAuth)
	exec("INSERT INTO keygen_ca(id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem) VALUES(1,$1,'synthetic',$2,$3)",
		string(caPEM), string(clientPEM), string(clientKey))
	agent := jobAgent(t, ca, serverPEM, serverKey, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/entryRosterEpoch" {
			gateFirst.Do(func() {
				close(probeStarted)
				select {
				case <-resumeProbe:
				case <-r.Context().Done():
				}
			})
		}

		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/entryRosterEpoch":
			probeCalls++
			if failGET {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"epoch": epoch, "owned": owned})
		case r.Method == http.MethodGet && r.URL.Path == "/entryDrawingState":
			_ = json.NewEncoder(w).Encode(map[string]string{"mode": "legacy", "stateDigest": stateDigest})
		case r.Method == http.MethodPost && r.URL.Path == "/reconcileUser":
			var cmd struct {
				UserID   uuid.UUID       `json:"userId"`
				Revision int64           `json:"revision"`
				Add      json.RawMessage `json:"add"`
			}
			if json.NewDecoder(r.Body).Decode(&cmd) != nil || cmd.UserID != noScope || cmd.Revision <= 0 || len(cmd.Add) != 0 {
				t.Error("unexpected ordinary delivery during roster polling")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("X-IceSlab-AWG-Check", "1")
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "userId": cmd.UserID, "revision": cmd.Revision})

		case r.Method == http.MethodPost && r.URL.Path == "/reconcileEntryUser":
			var cmd struct {
				UserID        uuid.UUID           `json:"userId"`
				Revision      int64               `json:"revision"`
				Add           wire.AddUserRequest `json:"add"`
				Digest        string              `json:"drawingDigest"`
				State         string              `json:"expectedState"`
				RequiredEpoch string              `json:"requiredRosterEpoch"`
			}
			if json.NewDecoder(r.Body).Decode(&cmd) != nil || (cmd.UserID != a && cmd.UserID != b) ||
				cmd.Revision <= 0 || cmd.State != stateDigest || cmd.RequiredEpoch != epoch || !owned || cmd.Add.InboundIDs == nil ||
				!slices.Equal(*cmd.Add.InboundIDs, []string{binding.String()}) || len(cmd.Digest) != 64 {
				t.Error("unexpected subscriber or scope in roster reconcile")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if releaseOnPost {
				releaseOnPost, owned = false, false
				w.WriteHeader(http.StatusConflict)
				return
			}

			received[cmd.UserID]++
			w.Header().Set("X-IceSlab-AWG-Check", "1")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "userId": cmd.UserID, "revision": cmd.Revision, "drawingDigest": cmd.Digest,
			})
		default:
			t.Error("unexpected route in roster recovery fixture")
			w.WriteHeader(http.StatusNotFound)
		}
	})
	defer agent.Close()
	defer releaseProbe()
	exec(`INSERT INTO nodes(id,name,address,status,heartbeat_secret,last_inbound_sync_at,updated_at)
		VALUES($1,$2,$3,'online','fixture',now(),now()),($4,$5,'192.0.2.40','online','fixture',now(),now())`,
		entry, entry.String(), strings.TrimPrefix(agent.URL, "https://"), exit, exit.String())
	exec("INSERT INTO cascades(id,name,enabled,updated_at) VALUES($1,$2,true,now())", cascade, cascade.String())
	exec("INSERT INTO cascade_positions(id,cascade_id,position,entry_protocol) VALUES($1,$2,0,'xray')", pos, cascade)
	exec("INSERT INTO cascade_position_nodes(position_id,node_id) VALUES($1,$2)", pos, entry)
	exec("INSERT INTO cascade_directions(id,cascade_id,tag) VALUES($1,$2,1)", dir, cascade)
	exec("INSERT INTO cascade_direction_nodes(direction_id,node_id) VALUES($1,$2)", dir, exit)
	exec(`INSERT INTO cascade_links(id,cascade_id,from_node_id,to_node_id,direction_tag,protocol,config,port)
		VALUES($1,$2,$3,$4,1,'shadowsocks','{"protocol":"shadowsocks","port":24000,"psk":"synthetic","method":"aes-128-gcm"}',24000)`,
		uuid.New(), cascade, entry, exit)
	exec("INSERT INTO profiles(id,name,protocol,config) VALUES($1,$2,'xray','{}')", profile, profile.String())
	exec("INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,443,'tcp')", binding, profile, entry)
	exec("INSERT INTO hosts(id,binding_id,updated_at) VALUES($1,$2,now())", uuid.New(), binding)
	exec("INSERT INTO groups(id,name,updated_at) VALUES($1,$2,now())", squad, squad.String())
	exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", squad, profile)
	for _, id := range people {
		exec(`INSERT INTO users(id,short_id,username,status,subscription_token,hysteria_password,
			amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at)
			VALUES($1,$2,$3,'active',$3,'fixture','fixture','fixture','fixture',$4,now())`,
			id, id.String()[:8], id.String(), uuid.New())
		if id != noScope {
			exec("INSERT INTO group_members(group_id,user_id) VALUES($1,$2)", squad, id)
		}
	}
	exec("UPDATE users SET expire_at=now()-interval '1 hour' WHERE id=$1", expired)
	exec("UPDATE users SET status='disabled' WHERE id=$1", disabled)

	client, err := river.NewClient(riverpgxv5.New(db), &river.Config{Schema: "panel", Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	insert := func(args river.JobArgs, opts *river.InsertOpts) int64 {
		t.Helper()
		result, err := client.Insert(ctx, args, opts)
		if err != nil {
			t.Fatal(err)
		}
		return result.Job.ID
	}
	opt := river.InsertOpts{
		Queue: "memberships", ScheduledAt: time.Now().Add(time.Hour),
		UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
			rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable, rivertype.JobStateRunning, rivertype.JobStateScheduled,
		}},
	}
	old := insert(membership.NodeChange{UserID: b, NodeID: entry}, &opt)
	exec("UPDATE panel.river_job SET state='completed', finalized_at=now() WHERE id=$1", old)

	workerCtx, stopWorker := context.WithCancel(ctx)
	workerDone := make(chan error, 1)
	go func() { workerDone <- membership.Run(workerCtx, db, logger) }()
	defer func() {
		stopWorker()
		if err := <-workerDone; err != nil {
			t.Error("membership runner did not stop cleanly")
		}
	}()
	wait := func(name string, condition func() bool) {
		t.Helper()
		deadline := time.NewTimer(20 * time.Second)
		defer deadline.Stop()
		timer := time.NewTicker(40 * time.Millisecond)
		defer timer.Stop()
		for !condition() {
			select {
			case <-ctx.Done():
				t.Fatalf("fixture stopped waiting for %s", name)
			case <-deadline.C:
				t.Fatalf("timed out waiting for %s", name)
			case <-timer.C:
			}
		}
	}
	saved := func(want string) bool {
		var got string
		err := db.QueryRow(ctx, "SELECT epoch FROM panel.entry_roster_epochs WHERE node_id=$1", entry).Scan(&got)
		return err == nil && got == want
	}
	ack := func(aCount, bCount int) bool {
		mu.Lock()
		defer mu.Unlock()
		return received[a] == aCount && received[b] == bCount
	}
	probe := func() int64 {
		return insert(rosterProbeFixture{NodeID: entry}, &river.InsertOpts{Queue: "memberships_entry_roster"})
	}
	jobState := func(job int64, want string) bool {
		var actual string
		err := db.QueryRow(ctx, "SELECT state::text FROM panel.river_job WHERE id=$1", job).Scan(&actual)
		return err == nil && actual == want
	}
	jobOwnershipChanged := func(id int64) bool {
		var retired bool
		err := db.QueryRow(ctx, `SELECT state='completed' AND metadata->'output'->>'state' = 'ownership-changed'
			FROM panel.river_job WHERE id=$1`, id).Scan(&retired)
		return err == nil && retired
	}

	childCount := func(want int) bool {
		var count, invalid int
		err := db.QueryRow(ctx, `SELECT count(*),count(*) FILTER (WHERE args->>'nodeId' IS DISTINCT FROM $1::text
			OR NOT (args->>'userId' = ANY($2::text[])) OR (args - 'userId' - 'nodeId' - 'epoch') <> '{}'::jsonb
			OR coalesce(args->>'epoch','') NOT IN ($3,$4))
			FROM panel.river_job WHERE kind='membership_entry_restore'`, entry, []string{a.String(), b.String()}, first, second).Scan(&count, &invalid)
		return err == nil && count == want && invalid == 0
	}
	select {
	case <-probeStarted:
	case <-time.After(15 * time.Second):
		t.Fatal("RunOnStart did not schedule a roster probe")
	}
	noScopeJob := insert(membership.NodeChange{UserID: noScope, NodeID: entry}, &river.InsertOpts{Queue: "memberships"})
	wait("ordinary admission withdrawal while the startup probe is held", func() bool {
		return jobState(noScopeJob, "completed")
	})
	var uncheckpointed bool
	if err := db.QueryRow(ctx, "SELECT NOT EXISTS (SELECT 1 FROM panel.entry_roster_epochs WHERE node_id=$1)", entry).Scan(&uncheckpointed); err != nil || !uncheckpointed {
		t.Fatal("test did not hold the startup probe through the ordinary delivery")
	}
	exec("DELETE FROM panel.river_job WHERE id=$1", noScopeJob)
	releaseProbe()

	wait("periodic first recovery", func() bool { return saved(first) && ack(1, 1) && childCount(2) })
	repeat := probe()
	wait("same epoch completion", func() bool { return jobState(repeat, "completed") })
	if !childCount(2) || !ack(1, 1) {
		t.Fatal("unchanged epoch queued another roster")
	}

	mu.Lock()
	failGET = true
	mu.Unlock()
	failedGET := probe()
	wait("failed GET retry", func() bool { return jobState(failedGET, "retryable") })
	if !saved(first) || !childCount(2) {
		t.Fatal("failed GET advanced checkpoint or spawned children")
	}

	exec(fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
		  IF NEW.node_id='%s' AND NEW.epoch=repeat('b',64)
		  THEN RAISE EXCEPTION 'synthetic roster commit rejection'; END IF;
		  RETURN NEW;
		END;
		$$;
		CREATE CONSTRAINT TRIGGER %s AFTER INSERT OR UPDATE ON panel.entry_roster_epochs
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION %s()`, object, entry, trigger, object))
	triggerAdded = true
	mu.Lock()
	failGET, epoch = false, second
	mu.Unlock()
	badCommit := probe()
	wait("checkpoint commit retry", func() bool { return jobState(badCommit, "retryable") })
	if !saved(first) || !childCount(2) || !ack(1, 1) {
		t.Fatal("checkpoint commit failure leaked a replay or advanced the epoch")
	}
	exec("DROP TRIGGER " + trigger + " ON panel.entry_roster_epochs; DROP FUNCTION " + object + "()")
	triggerAdded = false

	// Ordinary children can be pending or exhausted while a new generation
	// requires restoration. They cannot coalesce with the epoch-bound jobs.
	pending := insert(membership.NodeChange{UserID: a, NodeID: entry}, &opt)
	exhausted := insert(membership.NodeChange{UserID: b, NodeID: entry}, &opt)
	exec("UPDATE panel.river_job SET state='pending' WHERE id=$1", pending)
	exec("UPDATE panel.river_job SET attempt=max_attempts WHERE id=$1", exhausted)
	exec("UPDATE panel.river_job SET scheduled_at=now() WHERE id=$1", badCommit)
	wait("replayed generation checkpoint and ACKs", func() bool {
		return saved(second) && jobState(badCommit, "completed") && childCount(4) && ack(2, 2)
	})
	if !jobState(pending, "pending") || !jobState(exhausted, "scheduled") {
		t.Fatal("recovery changed ordinary children")
	}

	stale := insert(rosterRestoreFixture{NodeID: entry, UserID: a, Epoch: first}, &river.InsertOpts{Queue: "memberships_entry_roster"})
	wait("old generation child", func() bool { return jobOwnershipChanged(stale) })
	if !ack(2, 2) {
		t.Fatal("an old generation restored access")
	}

	// An agent ACK is still provisional until River can commit the receipt.
	triggerTable = "panel.river_job"
	exec(fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
		  IF NEW.kind='membership_entry_restore' AND NEW.state='completed'
		    AND NEW.args->>'userId'='%s' AND NEW.metadata->'output'->>'state'='acknowledged'
		  THEN RAISE EXCEPTION 'synthetic restore receipt commit rejection'; END IF;
		  RETURN NEW;
		END;
		$$;
		CREATE CONSTRAINT TRIGGER %s AFTER UPDATE ON panel.river_job
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION %s()`, object, b, trigger, object))
	triggerAdded = true
	failedReceipt := insert(rosterRestoreFixture{NodeID: entry, UserID: b, Epoch: second}, &river.InsertOpts{Queue: "memberships_entry_roster"})
	var lastReceiptState string
	var callbackCount int
	wait("rollback after the restore ACK", func() bool {
		var state string
		var hasOutput bool
		err := db.QueryRow(ctx, `SELECT state::text, metadata->'output' IS NOT NULL FROM panel.river_job WHERE id=$1`, failedReceipt).Scan(&state, &hasOutput)
		mu.Lock()
		callbackCount = received[b]
		mu.Unlock()
		if err == nil && lastReceiptState != state {
			t.Logf("restore receipt state %s, ACKs for B %d, output present %t", state, callbackCount, hasOutput)
			lastReceiptState = state
		}
		return err == nil && state == "retryable" && callbackCount > 2
	})
	ackBeforeReceiptRetry := callbackCount
	var noReceipt bool
	if err := db.QueryRow(ctx, "SELECT metadata->'output' IS NULL FROM panel.river_job WHERE id=$1", failedReceipt).Scan(&noReceipt); err != nil ||
		!noReceipt || !saved(second) {
		t.Fatal("a failed receipt commit published an ACK or changed the committed checkpoint")
	}
	exec("DROP TRIGGER " + trigger + " ON panel.river_job; DROP FUNCTION " + object + "()")
	triggerAdded = false
	exec("UPDATE panel.river_job SET scheduled_at=now() WHERE id=$1", failedReceipt)
	wait("restore retry and durable receipt", func() bool {
		var published bool
		err := db.QueryRow(ctx, `SELECT state='completed' AND metadata->'output'->>'state'='acknowledged'
			FROM panel.river_job WHERE id=$1`, failedReceipt).Scan(&published)
		return err == nil && published && ack(2, ackBeforeReceiptRetry+1)
	})

	// Release after the child's preflight but before applying its POST.
	// A conflicted restore must retry only the same generation.
	mu.Lock()
	releaseOnPost = true
	mu.Unlock()
	inFlight := insert(rosterRestoreFixture{NodeID: entry, UserID: a, Epoch: second}, &river.InsertOpts{Queue: "memberships_entry_roster"})
	wait("ownership conflict after successful preflight", func() bool { return jobState(inFlight, "scheduled") })
	if !ack(2, ackBeforeReceiptRetry+1) {
		t.Fatal("the in-flight stale POST was applied")
	}
	exec("UPDATE panel.river_job SET scheduled_at=now() WHERE id=$1", inFlight)
	wait("conflicted child closed after new preflight", func() bool { return jobOwnershipChanged(inFlight) })

	unowned := probe()
	wait("unowned probe", func() bool { return jobState(unowned, "completed") })
	var cleared bool
	if err := db.QueryRow(ctx, "SELECT NOT EXISTS (SELECT 1 FROM panel.entry_roster_epochs WHERE node_id=$1)", entry).Scan(&cleared); err != nil ||
		!cleared || !childCount(7) {
		t.Fatal("an unowned entry kept its checkpoint or added delivery jobs")
	}
	// Model a deferred same-generation child that starts only after the
	// agent has relinquished ownership. Neither a grant nor a remove is sent.
	released := insert(rosterRestoreFixture{NodeID: entry, UserID: b, Epoch: second}, &river.InsertOpts{Queue: "memberships_entry_roster"})
	wait("queued child after release", func() bool { return jobOwnershipChanged(released) })
	if !ack(2, ackBeforeReceiptRetry+1) {
		t.Fatal("a queued restore reclaimed an unowned entry")
	}

	mu.Lock()
	defer mu.Unlock()
	if probeCalls < 5 {
		t.Error("expected periodic discovery, same epoch, network failure, commit failure and retry probes")
	}
}
