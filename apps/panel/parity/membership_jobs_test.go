package parity_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

type membershipJobsScenario int

const (
	membershipRegistered membershipJobsScenario = iota
	membershipCoalescing
	membershipCompletionRollback
)

func TestRegisteredMembershipJobs(t *testing.T) {
	testRegisteredMembershipJobs(t, membershipRegistered)
}

func TestMembershipJobsCoalesceAndFenceCompletion(t *testing.T) {
	testRegisteredMembershipJobs(t, membershipCoalescing)
}

func TestMembershipCompletionRollbackKeepsPreviousReceipt(t *testing.T) {
	testRegisteredMembershipJobs(t, membershipCompletionRollback)
}

func testRegisteredMembershipJobs(t *testing.T, scenario membershipJobsScenario) {
	t.Helper()
	dsn := os.Getenv("MEMBERSHIP_JOBS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set the dedicated loopback MEMBERSHIP_JOBS_TEST_DATABASE_URL")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || !membershipJobsLoopback(cfg.ConnConfig.Host) {
		t.Fatal("expected a dedicated loopback membership integration database")
	}
	for _, fallback := range cfg.ConnConfig.Fallbacks {
		if !membershipJobsLoopback(fallback.Host) {
			t.Fatal("membership integration database fallback must also be local")
		}
	}
	if otherDSN := os.Getenv("PANEL_TEST_DATABASE_URL"); otherDSN != "" {
		other, err := pgxpool.ParseConfig(otherDSN)
		if err == nil && other.ConnConfig.Database == cfg.ConnConfig.Database && other.ConnConfig.Port == cfg.ConnConfig.Port {
			t.Fatal("membership fixture needs a database separate from PANEL_TEST_DATABASE_URL")
		}
	}

	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	const application = "iceslab-membership-jobs-fixture"
	cfg.ConnConfig.RuntimeParams["application_name"] = application
	cfg.ConnConfig.RuntimeParams["search_path"] = "public"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("cannot open test database")
	}
	defer pool.Close()

	guard, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal("cannot connect to membership fixture database")
	}
	defer guard.Release()
	var locked bool
	if err := guard.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtextextended('iceslab.membership.jobs.fixture',0))").Scan(&locked); err != nil || !locked {
		t.Fatal("membership fixture database is already in use")
	}
	defer func() {
		unlock, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _ = guard.Exec(unlock, "SELECT pg_advisory_unlock(hashtextextended('iceslab.membership.jobs.fixture',0))")
	}()

	// Guard the dedicated database before creating migration or fixture tables.
	var empty, hasQueue bool
	if err := guard.QueryRow(ctx, `SELECT
		NOT EXISTS (SELECT 1 FROM public.users) AND NOT EXISTS (SELECT 1 FROM public.nodes)
		AND NOT EXISTS (SELECT 1 FROM public.keygen_ca)
		AND NOT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname=current_database()
			AND backend_type='client backend' AND application_name IS DISTINCT FROM $1),
		to_regclass('panel.river_job') IS NOT NULL`, application).Scan(&empty, &hasQueue); err != nil || !empty {
		t.Fatal("expected an empty, unused membership fixture database")
	}
	if hasQueue {
		if err := guard.QueryRow(ctx, "SELECT NOT EXISTS (SELECT 1 FROM panel.river_job)").Scan(&empty); err != nil || !empty {
			t.Fatal("expected an empty membership fixture queue")
		}
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := membership.Migrate(ctx, pool, logger); err != nil {
		t.Fatal("cannot migrate the test River schema")
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatalf("test fixture SQL: %v", err)
		}
	}
	user, group, fastNode, slowNode := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	fixtureName := "fixture_membership_" + user.String()[:8]
	objectName := "fixture_membership_" + strings.ReplaceAll(user.String(), "-", "")
	trigger := pgx.Identifier{objectName}.Sanitize()
	object := pgx.Identifier{"panel", objectName}.Sanitize()
	var fixtureCA string
	var faultTableCreated, faultTriggerCreated bool
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if faultTriggerCreated {
			if _, err := pool.Exec(cleanup, "DROP TRIGGER "+trigger+" ON panel.river_job; DROP FUNCTION "+object+"()"); err != nil {
				t.Error("could not remove test trigger")
			}
		}
		if faultTableCreated {
			if _, err := pool.Exec(cleanup, "DROP TABLE "+object); err != nil {
				t.Error("could not remove test fault table")
			}
		}
		var probes int
		if err := pool.QueryRow(cleanup, "SELECT count(*) FROM panel.river_job WHERE kind='membership_entry_roster_probe'").Scan(&probes); err != nil || probes != 0 {
			t.Error("a fixture without entries queued roster probes")
		}
		_, err := pool.Exec(cleanup, "DELETE FROM panel.river_job WHERE args->>'userId'=$1::text OR kind='membership_entry_roster_sweep'", user)
		if err != nil {
			t.Error("could not remove test jobs")
		}
		for _, step := range []struct {
			sql string
			id  any
		}{{"DELETE FROM nodes WHERE id=ANY($1::uuid[])", []uuid.UUID{fastNode, slowNode}}, {"DELETE FROM keygen_ca WHERE id=1 AND cert_pem=$1", fixtureCA},
			{"DELETE FROM users WHERE id=$1", user}, {"DELETE FROM groups WHERE id=$1", group}} {
			if _, err := pool.Exec(cleanup, step.sql, step.id); err != nil {
				t.Error("could not remove test row")
			}
		}
	}()
	exec(`INSERT INTO users (id,short_id,username,status,subscription_token,hysteria_password,amneziawg_private_key,
		amneziawg_public_key,naive_password,xray_uuid,updated_at)
		VALUES ($1,$2,$3,'active',$3,'fixture','fixture','fixture','fixture',gen_random_uuid(),now())`, user, user.String()[:8], fixtureName)
	exec("INSERT INTO groups (id,name,updated_at) VALUES ($1,$2,now())", group, fixtureName)
	exec("CREATE TABLE " + object + " (enabled boolean NOT NULL); INSERT INTO " + object + " VALUES (true)")
	faultTableCreated = true
	exec(fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
		  IF NEW.kind='membership_reconcile' AND NEW.state='completed' AND OLD.state='running'
		     AND NEW.args->>'userId'='%s' AND (SELECT enabled FROM %s)
		  THEN RAISE EXCEPTION 'synthetic failure after fanout insert'; END IF;
		  RETURN NEW;
		END;
		$$;
		CREATE TRIGGER %s BEFORE UPDATE OF state ON panel.river_job
		FOR EACH ROW EXECUTE FUNCTION %s()`, object, user, object, trigger, object))
	faultTriggerCreated = true

	ca, caKey, caPEM, _ := jobCert(t, nil, nil, 1, 0)
	_, _, serverPEM, serverKey := jobCert(t, ca, caKey, 2, x509.ExtKeyUsageServerAuth)
	_, _, clientPEM, clientKey := jobCert(t, ca, caKey, 3, x509.ExtKeyUsageClientAuth)
	exec("INSERT INTO keygen_ca (id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem) VALUES (1,$1,'unused',$2,$3)",
		string(caPEM), string(clientPEM), string(clientKey))
	fixtureCA = string(caPEM)

	type delivery struct {
		UserID   uuid.UUID       `json:"userId"`
		Revision int64           `json:"revision"`
		Add      json.RawMessage `json:"add"`
	}
	receive := func(w http.ResponseWriter, r *http.Request) (delivery, bool) {
		var d delivery
		if r.Method != http.MethodPost || r.URL.Path != "/reconcileUser" || json.NewDecoder(r.Body).Decode(&d) != nil ||
			d.UserID != user || d.Revision <= 0 {
			http.Error(w, "bad synthetic command", http.StatusBadRequest)
			t.Error("worker sent an unexpected reconciliation command")
			return d, false
		}
		return d, true
	}
	type receipt struct {
		binding  string
		revision int64
	}
	var fastRevision, slowRevision atomic.Int64
	var slowCalls atomic.Int64
	var slowReceipt atomic.Pointer[receipt]
	var unavailable, recovered atomic.Bool
	slowStarted, canceled := make(chan struct{}, 1), make(chan struct{}, 1)
	fast := jobAgent(t, ca, serverPEM, serverKey, func(w http.ResponseWriter, r *http.Request) {
		d, ok := receive(w, r)
		if !ok {
			return
		}
		if len(d.Add) != 0 {
			t.Error("healthy node received scope intended for another node")
			http.Error(w, "unexpected synthetic scope", http.StatusBadRequest)
			return
		}
		fastRevision.Store(d.Revision)
		w.Header().Set("X-IceSlab-AWG-Check", "1")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "userId": d.UserID, "revision": d.Revision})
	})
	defer fast.Close()
	slow := jobAgent(t, ca, serverPEM, serverKey, func(w http.ResponseWriter, r *http.Request) {
		d, ok := receive(w, r)
		if !ok {
			return
		}
		slowCalls.Add(1)
		slowRevision.Store(d.Revision)
		if recovered.Load() {
			got := receipt{revision: d.Revision}
			if len(d.Add) != 0 {
				var add struct {
					InboundIDs []string `json:"inboundIds"`
				}
				if err := json.Unmarshal(d.Add, &add); err != nil || len(add.InboundIDs) != 1 {
					t.Error("recovered node did not receive exactly one scoped binding")
					http.Error(w, "invalid synthetic scope", http.StatusBadRequest)
					return
				}
				got.binding = add.InboundIDs[0]
			}
			slowReceipt.Store(&got)
			w.Header().Set("X-IceSlab-AWG-Check", "1")
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "userId": d.UserID, "revision": d.Revision})
			return
		}
		if unavailable.Load() {
			http.Error(w, "synthetic private error details", http.StatusServiceUnavailable)
			return
		}
		select {
		case slowStarted <- struct{}{}:
		default:
		}
		<-r.Context().Done()
		select {
		case canceled <- struct{}{}:
		default:
		}
	})
	defer slow.Close()
	for _, node := range []struct {
		id      uuid.UUID
		address string
	}{{fastNode, fast.Listener.Addr().String()}, {slowNode, slow.Listener.Addr().String()}} {
		exec(`INSERT INTO nodes (id,address,name,status,heartbeat_secret,updated_at)
			VALUES ($1,$2,$3,'online','fixture',now())`, node.id, node.address, "fixture-"+node.id.String())
	}

	queue, err := membership.NewQueue(pool, logger)
	if err != nil {
		t.Fatal(err)
	}
	writer := users.NewMembershipWriter(pool, queue)
	if _, err := writer.ReplaceMembership(ctx, user, []uuid.UUID{group}); err != nil {
		t.Fatal(err)
	}

	start := func() (context.CancelFunc, <-chan error) {
		t.Helper()
		running, stop := context.WithCancel(ctx)
		t.Cleanup(stop)
		done := make(chan error, 1)
		go func() { done <- membership.Run(running, pool, logger) }()
		return stop, done
	}
	stop := func(cancel context.CancelFunc, done <-chan error) {
		t.Helper()
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("worker stop: %v", err)
			}
		case <-time.After(16 * time.Second):
			t.Fatal("worker did not stop within its grace period")
		}
	}
	eventually := func(query string, args ...any) {
		t.Helper()
		wait, cancel := context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
		tick := time.NewTicker(75 * time.Millisecond)
		defer tick.Stop()
		for {
			var ok bool
			if err := pool.QueryRow(wait, query, args...).Scan(&ok); err != nil {
				t.Fatalf("worker state probe: %v", err)
			}
			if ok {
				return
			}
			select {
			case <-tick.C:
			case <-wait.Done():
				// Only synthetic queue state: do not log payloads or peer data.
				var states string
				_ = pool.QueryRow(ctx, `SELECT coalesce(string_agg(format('%s:%s:%s/%s:snoozes=%s',kind,state,attempt,max_attempts,
					coalesce(metadata->>'snoozes','0')), ', ' ORDER BY id),'empty') FROM panel.river_job WHERE args->>'userId'=$1`, user.String()).Scan(&states)
				t.Fatalf("expected worker state did not arrive; test jobs: %s", states)
			}
		}
	}
	stopFirst, first := start()
	defer stopFirst()
	eventually(`SELECT EXISTS (SELECT 1 FROM panel.river_job WHERE kind='membership_reconcile' AND state='retryable')
		AND NOT EXISTS (SELECT 1 FROM panel.river_job WHERE kind='membership_node')`)
	t.Log("parent failed after child insert and left no committed children")
	exec("UPDATE " + object + " SET enabled=false")
	exec("UPDATE panel.river_job SET scheduled_at=now() WHERE kind='membership_reconcile' AND state='retryable' AND args->>'userId'=$1::text", user)
	eventually(`SELECT EXISTS (SELECT 1 FROM panel.river_job WHERE kind='membership_reconcile' AND state='completed' AND attempt>=2)
		AND (SELECT count(DISTINCT args->>'nodeId')=2 AND count(*)=2 AND bool_and(args=jsonb_build_object(
			'userId',$1::uuid,'nodeId',(args->>'nodeId')::uuid)) FROM panel.river_job WHERE kind='membership_node')
		AND EXISTS (SELECT 1 FROM panel.river_job WHERE args->>'nodeId'=$2::text AND state='completed'
			AND metadata #>> '{output,state}'='acknowledged' AND metadata #>> '{output,action}'='remove')
		AND EXISTS (SELECT 1 FROM panel.river_job WHERE args->>'nodeId'=$3::text AND state='running')`, user, fastNode, slowNode)
	if fastRevision.Load() <= 0 {
		t.Fatal("healthy agent did not confirm a revision")
	}
	eventually(`SELECT COALESCE((SELECT (metadata #>> '{output,revision}')::bigint=$2
		FROM panel.river_job WHERE args->>'nodeId'=$1::text), false)`, fastNode, fastRevision.Load())
	select {
	case <-slowStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("healthy completion was not observed alongside an active slow request")
	}
	stoppedRevision := slowRevision.Load()
	stop(stopFirst, first)
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("stopping the worker did not cancel the slow HTTP request")
	}
	t.Log("healthy child completed while slow child was running, worker stop canceled the latter")

	lockConn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{subscribers.MembershipLockName(user), "iceslab.membership-node:" + user.String() + ":" + slowNode.String()} {
		var lockable bool
		err = lockConn.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtextextended($1,0))", name).Scan(&lockable)
		if err != nil || !lockable {
			lockConn.Release()
			t.Fatal("worker left a session lock behind after stop")
		}
	}
	if _, err := lockConn.Exec(ctx, "SELECT pg_advisory_unlock_all()"); err != nil {
		_ = lockConn.Hijack().Close(ctx)
		t.Fatal("could not release test lock probe")
	}
	lockConn.Release()

	unavailable.Store(true)
	exec("UPDATE panel.river_job SET scheduled_at=now() WHERE args->>'nodeId'=$1::text", slowNode)
	stopSecond, second := start()
	defer stopSecond()
	eventually(`SELECT EXISTS (SELECT 1 FROM panel.river_job WHERE args->>'nodeId'=$1::text
		AND state='scheduled' AND attempt=0 AND metadata #>> '{output,state}'='agent-unconfirmed'
		AND (metadata #>> '{output,revision}')::bigint>$2 AND scheduled_at BETWEEN now() AND now()+interval '15 seconds' 
		AND NOT coalesce(errors::text,'') LIKE '%synthetic private error details%')`, slowNode, stoppedRevision)
	t.Log("unavailable child stayed scheduled as agent-unconfirmed with a fresh revision")
	if scenario == membershipRegistered {
		calls := slowCalls.Load()
		exec("UPDATE nodes SET status='disabled' WHERE id=$1", slowNode)
		exec("UPDATE panel.river_job SET scheduled_at=now() WHERE args->>'nodeId'=$1::text", slowNode)
		eventually(`SELECT EXISTS (SELECT 1 FROM panel.river_job WHERE args->>'nodeId'=$1::text
			AND state='completed' AND metadata #>> '{output,state}'='node-inactive')`, slowNode)
		if slowCalls.Load() != calls {
			t.Fatal("inactive node was contacted again")
		}
		t.Log("inactive child completed durably without contacting its former node")
		stop(stopSecond, second)
		return
	}

	grant, profile, binding, host := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, step := range []struct {
			sql string
			id  uuid.UUID
		}{{"DELETE FROM hosts WHERE id=$1", host}, {"DELETE FROM profile_node_bindings WHERE id=$1", binding},
			{"DELETE FROM profiles WHERE id=$1", profile}, {"DELETE FROM groups WHERE id=$1", grant}} {
			if _, err := pool.Exec(cleanup, step.sql, step.id); err != nil {
				t.Error("could not remove synthetic grant")
			}
		}
	}()
	exec("INSERT INTO groups(id,name,updated_at) VALUES($1,$2,now())", grant, fixtureName+"-grant")
	exec("INSERT INTO profiles(id,name,protocol,config) VALUES($1,$2,'xray','{}')", profile, fixtureName+"-profile")
	exec("INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,443,'tcp')", binding, profile, slowNode)
	exec("INSERT INTO hosts(id,binding_id,updated_at) VALUES($1,$2,now())", host, binding)
	exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", grant, profile)
	exec("UPDATE nodes SET last_inbound_sync_at=now() WHERE id=$1", slowNode)

	replace := func(squad uuid.UUID) {
		t.Helper()
		if _, err := writer.ReplaceMembership(ctx, user, []uuid.UUID{squad}); err != nil {
			t.Fatal(err)
		}
	}
	// Park the offline delivery so a slow test runner cannot reach the normal
	// retry deadline before all three edits have entered the parent queue.
	var oldID int64
	var due time.Time
	if err := pool.QueryRow(ctx, `UPDATE panel.river_job SET scheduled_at=now()+interval '3 minutes'
		WHERE args->>'nodeId'=$1::text AND state='scheduled' RETURNING id,scheduled_at`, slowNode).Scan(&oldID, &due); err != nil {
		t.Fatal("could not park the offline child")
	}
	calls := slowCalls.Load()
	for _, squad := range []uuid.UUID{grant, group, grant} {
		replace(squad)
	}
	eventually(`SELECT (SELECT count(*)=4 FROM panel.river_job WHERE kind='membership_reconcile' AND state='completed')
		AND (SELECT count(*)=1 AND bool_and(id=$2 AND state='scheduled' AND scheduled_at=$3)
			FROM panel.river_job WHERE args->>'nodeId'=$1::text)`, slowNode, oldID, due)
	if slowCalls.Load() != calls {
		t.Fatal("queued edits forced an extra offline request")
	}
	t.Log("three roots preserved one offline child and its original retry schedule")

	if scenario == membershipCompletionRollback {
		var previousOutput string
		if err := pool.QueryRow(ctx, "SELECT (metadata->'output')::text FROM panel.river_job WHERE id=$1", oldID).Scan(&previousOutput); err != nil {
			t.Fatal("offline child did not have a previous receipt")
		}

		// A deferred trigger rejects the transaction at COMMIT, after the
		// agent's ACK, JobUpdateTx and JobCompleteTx have all succeeded.
		rollbackName := pgx.Identifier{objectName + "_rollback"}.Sanitize()
		rollbackObject := pgx.Identifier{"panel", objectName + "_rollback"}.Sanitize()
		exec(fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN RAISE EXCEPTION 'synthetic rollback at child completion commit'; END;
			$$;
			CREATE CONSTRAINT TRIGGER %s AFTER UPDATE ON panel.river_job DEFERRABLE INITIALLY DEFERRED
			FOR EACH ROW WHEN (NEW.id=%d AND OLD.state='running' AND NEW.state='completed')
			EXECUTE FUNCTION %s()`, rollbackObject, rollbackName, oldID, rollbackObject))
		dropFault := "DROP TRIGGER " + rollbackName + " ON panel.river_job; DROP FUNCTION " + rollbackObject + "()"
		faultInstalled := true
		defer func() {
			if faultInstalled {
				cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if _, err := pool.Exec(cleanup, dropFault); err != nil {
					t.Error("could not remove synthetic commit fault")
				}
			}
		}()
		recovered.Store(true)
		exec("UPDATE panel.river_job SET scheduled_at=now() WHERE id=$1", oldID)
		eventually(`SELECT EXISTS (SELECT 1 FROM panel.river_job WHERE id=$1 AND state='retryable'
			AND errors::text LIKE '%synthetic rollback at child completion commit%')`, oldID)
		add := slowReceipt.Load()
		if add == nil || add.binding != binding.String() {
			t.Fatal("the loopback agent did not acknowledge the original grant")
		}
		var kept bool
		if err := pool.QueryRow(ctx, `SELECT (metadata->'output') IS NOT DISTINCT FROM $2::jsonb
			FROM panel.river_job WHERE id=$1`, oldID, previousOutput).Scan(&kept); err != nil || !kept {
			t.Fatalf("rolled-back completion exposed a new receipt: %v", err)
		}
		t.Log("post-ACK commit failure left the child retryable with its previous output")
		stop(stopSecond, second)

		// Preserve the old retry across a later writer commit. A successful
		// attempt must read the new scope and finalize this same child.
		exec("UPDATE panel.river_job SET scheduled_at=now()+interval '3 minutes' WHERE id=$1", oldID)
		exec(dropFault)
		faultInstalled = false
		replace(group)
		stopRetry, retry := start()
		defer stopRetry()
		eventually(`SELECT (SELECT count(*)=5 FROM panel.river_job WHERE kind='membership_reconcile' AND state='completed')
			AND (SELECT count(*)=1 AND bool_and(id=$2 AND state IN ('available','retryable','scheduled'))
				FROM panel.river_job WHERE kind='membership_node' AND args->>'nodeId'=$1::text)`, slowNode, oldID)
		exec("UPDATE panel.river_job SET scheduled_at=now() WHERE id=$1", oldID)
		eventually(`SELECT EXISTS (SELECT 1 FROM panel.river_job WHERE id=$1 AND state='completed'
			AND metadata #>> '{output,state}'='acknowledged' AND metadata #>> '{output,action}'='remove'
			AND (metadata #>> '{output,revision}')::bigint>$2)`, oldID, add.revision)
		remove := slowReceipt.Load()
		if remove == nil || remove.binding != "" || remove.revision <= add.revision {
			t.Fatal("the retry did not acknowledge the latest removal")
		}
		eventually(`SELECT EXISTS (SELECT 1 FROM panel.river_job WHERE id=$1 AND state='completed'
			AND (metadata #>> '{output,revision}')::bigint=$2)`, oldID, remove.revision)
		stop(stopRetry, retry)
		t.Log("the same child reread the last edit and published completed with its new ACK")
		return
	}

	// Stall the successful child's database completion after the remote ACK.
	// An older implementation released the user lock before this point.
	gateKey := objectName + ":complete"
	completionName := pgx.Identifier{objectName + "_complete"}.Sanitize()
	completionObject := pgx.Identifier{"panel", objectName + "_complete"}.Sanitize()
	exec(fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN PERFORM pg_advisory_xact_lock(hashtextextended('%s',0)); RETURN NEW; END;
		$$;
		CREATE TRIGGER %s BEFORE UPDATE OF state ON panel.river_job FOR EACH ROW
		WHEN (NEW.id=%d AND OLD.state='running' AND NEW.state='completed')
		EXECUTE FUNCTION %s()`, completionObject, gateKey, completionName, oldID, completionObject))
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := pool.Exec(cleanup, "DROP TRIGGER "+completionName+" ON panel.river_job; DROP FUNCTION "+completionObject+"()"); err != nil {
			t.Error("could not remove synthetic completion gate")
		}
	}()
	gate, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Release()
	if _, err := gate.Exec(ctx, "SELECT pg_advisory_lock(hashtextextended($1,0))", gateKey); err != nil {
		t.Fatal("could not hold synthetic completion gate")
	}
	gateLocked := true
	defer func() {
		if gateLocked {
			cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := gate.Exec(cleanup, "SELECT pg_advisory_unlock(hashtextextended($1,0))", gateKey); err != nil {
				_ = gate.Hijack().Close(cleanup)
			}
		}
	}()
	waitingOn := func(key string) {
		t.Helper()
		eventually(`WITH hash AS (SELECT hashtextextended($1,0) AS v)
			SELECT EXISTS (SELECT 1 FROM pg_locks,hash WHERE locktype='advisory' AND NOT granted AND objsubid=1
			  AND database=(SELECT oid FROM pg_database WHERE datname=current_database())
			  AND classid::bigint=((v>>32)&4294967295) AND objid::bigint=(v&4294967295))`, key)
	}
	recovered.Store(true)
	exec("UPDATE panel.river_job SET scheduled_at=now() WHERE id=$1", oldID)
	waitingOn(gateKey)
	add := slowReceipt.Load()
	if add == nil || add.binding != binding.String() {
		t.Fatal("recovered child did not read the latest granted binding")
	}
	written := make(chan error, 1)
	go func() {
		_, err := writer.ReplaceMembership(ctx, user, []uuid.UUID{group})
		written <- err
	}()
	waitingOn(subscribers.MembershipLockName(user))
	if _, err := gate.Exec(ctx, "SELECT pg_advisory_unlock(hashtextextended($1,0))", gateKey); err != nil {
		t.Fatal("could not release synthetic completion gate")
	}
	gateLocked = false
	select {
	case err := <-written:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("writer still blocked after durable completion")
	}
	eventually(`SELECT EXISTS (SELECT 1 FROM panel.river_job WHERE id=$2 AND state='completed'
		AND metadata #>> '{output,action}'='add' AND (metadata #>> '{output,revision}')::bigint=$3)
		AND EXISTS (SELECT 1 FROM panel.river_job WHERE args->>'nodeId'=$1::text AND id>$2 AND state='completed'
		AND metadata #>> '{output,action}'='remove' AND (metadata #>> '{output,revision}')::bigint>$3)`, slowNode, oldID, add.revision)
	t.Log("writer waited for durable completion; a different child delivered the subsequent removal")
	stop(stopSecond, second)

	// Simulate a worker on its last attempt dying before River finalized it.
	// This pair needs a deferred check, but the other node can deliver at once.
	var blockedID, previousFastID int64
	if err := pool.QueryRow(ctx, `SELECT
		max(id) FILTER (WHERE args->>'nodeId'=$1::text), max(id) FILTER (WHERE args->>'nodeId'=$2::text)
		FROM panel.river_job WHERE kind='membership_node'`, slowNode, fastNode).Scan(&blockedID, &previousFastID); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE panel.river_job SET state='running', attempt=max_attempts, attempted_at=now(), finalized_at=NULL WHERE id=$1`, blockedID)
	replace(grant)
	stopThird, third := start()
	defer stopThird()
	eventually(`SELECT NOT EXISTS (SELECT 1 FROM panel.river_job WHERE kind='membership_reconcile' AND state<>'completed')
		AND EXISTS (SELECT 1 FROM panel.river_job WHERE kind='membership_node_after' AND args->>'nodeId'=$1::text
			AND (args->>'blockedByJobId')::bigint=$2 AND state IN ('available','scheduled') AND (metadata->>'snoozes')::int>0)
		AND EXISTS (SELECT 1 FROM panel.river_job WHERE id=$2 AND state='running' AND attempt=max_attempts)
		AND EXISTS (SELECT 1 FROM panel.river_job WHERE kind='membership_node' AND args->>'nodeId'=$3::text
			AND id>$4 AND state='completed' AND metadata #>> '{output,state}'='acknowledged')`,
		slowNode, blockedID, fastNode, previousFastID)
	t.Log("healthy node acknowledged the new root while the exhausted pair remained running")

	exec("UPDATE panel.river_job SET state='discarded', finalized_at=now() WHERE id=$1", blockedID)
	eventually(`SELECT EXISTS (SELECT 1 FROM panel.river_job WHERE kind='membership_node' AND args->>'nodeId'=$1::text
		AND id>$2 AND state='completed' AND metadata #>> '{output,action}'='add')
		AND EXISTS (SELECT 1 FROM panel.river_job WHERE kind='membership_node_after' AND args->>'nodeId'=$1::text AND state='completed')
		AND (SELECT count(*)=1 FROM panel.river_job WHERE kind='membership_node' AND args->>'nodeId'=$3::text AND id>$4)`,
		slowNode, blockedID, fastNode, previousFastID)
	if receipt := slowReceipt.Load(); receipt == nil || receipt.binding != binding.String() || receipt.revision <= add.revision {
		t.Fatal("deferred pair lost the grant after the old delivery was discarded")
	}
	t.Log("deferred pair applied the grant after discard without repeating healthy delivery")
	stop(stopThird, third)
}

func jobCert(t *testing.T, issuer *x509.Certificate, signer ed25519.PrivateKey, serial int64, usage x509.ExtKeyUsage) (*x509.Certificate, ed25519.PrivateKey, []byte, []byte) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(serial), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature}
	if issuer == nil {
		cert.IsCA = true
		cert.KeyUsage |= x509.KeyUsageCertSign
		issuer, signer = cert, key
	} else {
		cert.ExtKeyUsage = []x509.ExtKeyUsage{usage}
		if usage == x509.ExtKeyUsageServerAuth {
			cert.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, issuer, pub, signer)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return parsed, key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
}

func jobAgent(t *testing.T, ca *x509.Certificate, serverPEM, serverKey []byte, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	pair, err := tls.X509KeyPair(serverPEM, serverKey)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	server := httptest.NewUnstartedServer(handler)
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{pair}, ClientCAs: roots,
		ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	return server
}

func membershipJobsLoopback(host string) bool {
	return host == "localhost" || net.ParseIP(host).IsLoopback()
}
