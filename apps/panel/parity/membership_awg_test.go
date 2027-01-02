package parity_test

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

type awgPeerDelivery struct {
	user       uuid.UUID
	bindings   []string
	ip1, ip3   string
	rejectedV2 int
}

// TestMembershipAWGPeerDelivery uses a real membership edit and both registered
// River workers. Only the node at the other end of the mTLS connection is fake.
func TestMembershipAWGPeerDelivery(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Second)
	defer cancel()
	pool := awgMembershipTestDatabase(t, ctx)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := membership.Migrate(ctx, pool, logger); err != nil {
		t.Fatal("migrate membership test queue:", err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal("AWG fixture SQL:", err)
		}
	}
	alice, bob, cara, node := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	ready, all, profileOnly, hostOnly := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	type binding struct{ profile, id, host uuid.UUID }
	newBinding := func() binding { return binding{uuid.New(), uuid.New(), uuid.New()} }
	xray, awg1, awg3 := newBinding(), newBinding(), newBinding()
	ca, caKey, caPEM, _ := jobCert(t, nil, nil, 1, 0)
	_, _, serverPEM, serverKey := jobCert(t, ca, caKey, 2, x509.ExtKeyUsageServerAuth)
	_, _, clientPEM, clientKey := jobCert(t, ca, caKey, 3, x509.ExtKeyUsageClientAuth)

	defer func() {
		clean, stop := context.WithTimeout(context.Background(), 8*time.Second)
		defer stop()
		for _, step := range []struct {
			sql  string
			args []any
		}{
			{`DROP TRIGGER IF EXISTS awg_last_attempt ON panel.river_job; DROP FUNCTION IF EXISTS panel.awg_last_attempt(); DROP TRIGGER IF EXISTS awg_peer_fault ON amneziawg_peers; DROP FUNCTION IF EXISTS panel.awg_peer_fault(); DROP SEQUENCE IF EXISTS panel.awg_peer_attempts`, nil},
			{`DELETE FROM panel.river_job WHERE args->>'userId' = ANY($1::text[]) OR kind='membership_entry_roster_sweep'`, []any{[]string{alice.String(), bob.String(), cara.String()}}},
			{`DELETE FROM users WHERE id=ANY($1::uuid[])`, []any{[]uuid.UUID{alice, bob, cara}}},
			{`DELETE FROM profiles WHERE id=ANY($1::uuid[])`, []any{[]uuid.UUID{xray.profile, awg1.profile, awg3.profile}}},
			{`DELETE FROM nodes WHERE id=$1`, []any{node}},
			{`DELETE FROM groups WHERE id=ANY($1::uuid[])`, []any{[]uuid.UUID{ready, all, profileOnly, hostOnly}}},
			{`DELETE FROM keygen_ca WHERE id=1 AND cert_pem=$1`, []any{string(caPEM)}},
		} {
			if _, err := pool.Exec(clean, step.sql, step.args...); err != nil {
				t.Error("could not clean AWG fixture:", err)
			}
		}
	}()
	pubKeys := map[uuid.UUID]string{}
	for _, user := range []uuid.UUID{alice, bob, cara} {
		key, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal("generate synthetic peer key:", err)
		}
		pubKeys[user] = base64.StdEncoding.EncodeToString(key.PublicKey().Bytes())
		exec(`INSERT INTO users(id,short_id,username,status,subscription_token,hysteria_password,amneziawg_private_key,
			amneziawg_public_key,naive_password,xray_uuid,updated_at)
			VALUES($1,$2,$3,'active',$3,'fixture',$4,$5,'fixture',gen_random_uuid(),now())`, user, user.String()[:8], "test_"+user.String()[:8], base64.StdEncoding.EncodeToString(key.Bytes()), pubKeys[user])
	}
	exec(`INSERT INTO keygen_ca(id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem)
		VALUES(1,$1,'unused',$2,$3)`, string(caPEM), string(clientPEM), string(clientKey))
	var refuse, legacy, cannotCheck atomic.Bool
	var mu sync.Mutex
	seen := make(map[int64]awgPeerDelivery)
	server := jobAgent(t, ca, serverPEM, serverKey, func(w http.ResponseWriter, r *http.Request) {
		var c entryJobCommand
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.Method != http.MethodPost ||
			json.NewDecoder(r.Body).Decode(&c) != nil || c.Revision <= 0 || pubKeys[c.UserID] == "" {
			t.Error("unexpected AWG delivery method, recipient or connection")
			http.Error(w, "invalid delivery", http.StatusBadRequest)
			return
		}
		got := awgPeerDelivery{user: c.UserID}
		if c.Add != nil {
			if c.Add.UserID != c.UserID.String() || c.Add.InboundIDs == nil || len(*c.Add.InboundIDs) == 0 {
				t.Error("unscoped AWG membership")
				http.Error(w, "invalid scope", http.StatusBadRequest)
				return
			}
			got.bindings = slices.Clone(*c.Add.InboundIDs)
			slices.Sort(got.bindings)
			got.ip1, got.ip3 = c.Add.Credentials.AmneziaWGAllowedIP, c.Add.Credentials.AmneziaWGAllowedIP3
			if (got.ip1 != "" || got.ip3 != "") && c.Add.Credentials.AmneziaWGPublicKey != pubKeys[c.UserID] {
				t.Error("AWG grant carries the wrong user's key")
			}
		}
		wantPath := "/reconcileUser"
		if got.ip1 != "" || got.ip3 != "" {
			wantPath = "/v2/reconcileUser"
		}
		if r.URL.Path != wantPath {
			t.Error("wrong reconciliation version for this scope")
			http.Error(w, "unexpected route", http.StatusBadRequest)
			return
		}
		old := legacy.Load()
		if wantPath == "/v2/reconcileUser" && (old || cannotCheck.Load()) {
			code := http.StatusNotFound
			if !old {
				code = http.StatusServiceUnavailable
			}
			mu.Lock()
			seen[c.Revision] = awgPeerDelivery{user: c.UserID, rejectedV2: code}
			mu.Unlock()
			if old {
				http.NotFound(w, r)
			} else {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(code)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "AWG_CHECK_UNAVAILABLE"})
			}
			return
		}
		mu.Lock()
		seen[c.Revision] = got
		mu.Unlock()
		if refuse.Load() {
			http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		if !old {
			w.Header().Set("X-IceSlab-AWG-Check", "1")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "userId": c.UserID, "revision": c.Revision})
	})
	defer server.Close()
	exec(`INSERT INTO nodes(id,address,name,status,heartbeat_secret,updated_at,last_inbound_sync_at)
		VALUES($1,$2,'awg-test','online','fixture',now(),now())`, node, server.Listener.Addr().String())
	for _, entry := range []struct {
		b                           binding
		protocol, transport, config string
		generation                  *int
		port                        int
	}{
		{xray, "xray", "tcp", "{}", nil, 1001},
		{awg1, "amneziawg", "udp", `{"subnet":"10.66.0.0/30"}`, new(1), 1002},
		{awg3, "amneziawg", "udp", `{"subnet":"10.67.0.0/29"}`, new(3), 1003},
	} {
		exec(`INSERT INTO profiles(id,name,protocol,awg_protocol,config) VALUES($1,$2,$3,$4,$5::jsonb)`, entry.b.profile, entry.b.profile.String(), entry.protocol, entry.generation, entry.config)
		exec(`INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,$4,$5)`, entry.b.id, entry.b.profile, node, entry.port, entry.transport)
		exec(`INSERT INTO hosts(id,binding_id,updated_at) VALUES($1,$2,now())`, entry.b.host, entry.b.id)
	}
	// Both a profile and its matching host must be reachable through one
	// squad. Each split squad has a nonempty allowlist for a different host.
	for _, entry := range []struct {
		id              uuid.UUID
		profiles, hosts []binding
	}{
		{ready, []binding{xray, awg3}, []binding{xray, awg3}},
		{all, []binding{xray, awg1, awg3}, []binding{xray, awg1, awg3}},
		{profileOnly, []binding{awg1}, []binding{xray}},
		{hostOnly, []binding{awg3}, []binding{awg1}},
	} {
		exec(`INSERT INTO groups(id,name,updated_at) VALUES($1,$2,now())`, entry.id, entry.id.String())
		for _, b := range entry.profiles {
			exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2)", entry.id, b.profile)
		}
		for _, b := range entry.hosts {
			exec("INSERT INTO group_hosts(group_id,host_id) VALUES($1,$2)", entry.id, b.host)
		}
	}

	queue, err := membership.NewQueue(pool, logger)
	if err != nil {
		t.Fatal(err)
	}
	writer := users.NewMembershipWriter(pool, queue)
	edit := func(user uuid.UUID, groups ...uuid.UUID) {
		t.Helper()
		if _, err := writer.ReplaceMembership(ctx, user, groups); err != nil {
			t.Fatal("replace membership:", err)
		}
	}
	startWorker := func() func() {
		workerCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- membership.Run(workerCtx, pool, logger) }()
		return sync.OnceFunc(func() {
			stop()
			select {
			case err := <-done:
				if err != nil {
					t.Error("stop worker:", err)
				}
			case <-time.After(16 * time.Second):
				t.Error("worker did not stop")
			}
		})
	}
	stopWorker := startWorker()
	defer func() { stopWorker() }()
	wake := func(user uuid.UUID) {
		t.Helper()
		exec(`UPDATE panel.river_job SET scheduled_at=now()
			WHERE kind='membership_node' AND args->>'userId'=$1 AND state IN ('scheduled','retryable')`, user.String())
	}

	revisions := map[uuid.UUID]int64{}
	receipt := func(user uuid.UUID, state, ip1, ip3 string, scope ...binding) {
		t.Helper()
		var want []string
		for _, b := range scope {
			want = append(want, b.id.String())
		}
		slices.Sort(want)
		deadline := time.Now().Add(16 * time.Second)
		for time.Now().Before(deadline) && ctx.Err() == nil {
			var rev int64
			err := pool.QueryRow(ctx, `SELECT coalesce(max((metadata#>>'{output,revision}')::bigint),0)
				FROM panel.river_job WHERE kind='membership_node' AND args->>'userId'=$1 AND args->>'nodeId'=$2
				AND metadata#>>'{output,state}'=$3 AND state=CASE WHEN $3='acknowledged'
				THEN 'completed'::panel.river_job_state ELSE 'scheduled'::panel.river_job_state END`, user.String(), node.String(), state).Scan(&rev)
			if err != nil {
				t.Fatal("read durable membership receipt:", err)
			}
			if rev > revisions[user] {
				mu.Lock()
				sent, ok := seen[rev]
				// A later safe receipt must not mask an intervening overbroad grant.
				for seq, req := range seen {
					if seq > revisions[user] && seq <= rev && req.user == user && (!slices.Equal(req.bindings, want) || req.ip1 != ip1 || req.ip3 != ip3) {
						mu.Unlock()
						t.Fatalf("revision %d sent a different scope or address before %s", seq, state)
					}
				}
				mu.Unlock()
				if !ok || sent.user != user {
					t.Fatalf("receipt %s without a matching node request", state)
				}
				revisions[user] = rev
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("no durable %s receipt after revision %d", state, revisions[user])
	}

	type peer struct {
		id uuid.UUID
		ip string
	}
	peers := func(user uuid.UUID) map[uuid.UUID]peer {
		t.Helper()
		rows, err := pool.Query(ctx, "SELECT profile_id,id,ip FROM amneziawg_peers WHERE user_id=$1", user)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[uuid.UUID]peer{}
		for rows.Next() {
			var profile, id uuid.UUID
			var ip string
			if err := rows.Scan(&profile, &id, &ip); err != nil {
				t.Fatal(err)
			}
			out[profile] = peer{id, ip}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	const a1 = "10.66.0.2"
	const a3 = "10.67.0.2"
	const b3 = "10.67.0.3"
	edit(alice, profileOnly, hostOnly)
	receipt(alice, "acknowledged", "", "")
	if len(peers(alice)) != 0 {
		t.Fatal("unrelated squads reserved a peer")
	}
	edit(alice, ready)
	receipt(alice, "acknowledged", "", a3, xray, awg3)
	only3 := peers(alice)
	if len(only3) != 1 || only3[awg3.profile].ip != a3 {
		t.Fatal("first grant must reserve only AWG 3.1")
	}

	// The sequence survives the failing insert transaction. This proves that
	// the missing address really was attempted when checking the fallback.
	exec(fmt.Sprintf(`CREATE SEQUENCE panel.awg_peer_attempts;
		CREATE FUNCTION panel.awg_peer_fault() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN PERFORM nextval('panel.awg_peer_attempts'); RAISE EXCEPTION 'synthetic peer allocation failure'; END $$;
		CREATE TRIGGER awg_peer_fault BEFORE INSERT ON amneziawg_peers FOR EACH ROW
		WHEN (NEW.user_id='%s'::uuid AND NEW.profile_id='%s'::uuid) EXECUTE FUNCTION panel.awg_peer_fault()`, alice, awg1.profile))
	edit(alice, all)
	receipt(alice, "awaiting-preparation", "", a3, xray, awg3)
	var attempted bool
	if err := pool.QueryRow(ctx, "SELECT is_called FROM panel.awg_peer_attempts").Scan(&attempted); err != nil || !attempted {
		t.Fatal("peer insertion was never attempted")
	}
	if !maps.Equal(peers(alice), only3) {
		t.Fatal("failed reservation changed the prepared peer")
	}
	refuse.Store(true)
	exec("DROP TRIGGER awg_peer_fault ON amneziawg_peers")
	wake(alice)
	receipt(alice, "agent-unconfirmed", a1, a3, xray, awg1, awg3)
	original := peers(alice)
	if len(original) != 2 || original[awg1.profile].ip != a1 || original[awg3.profile] != only3[awg3.profile] {
		t.Fatal("unexpected reservation before the node ACK")
	}
	refuse.Store(false)
	wake(alice)
	receipt(alice, "acknowledged", a1, a3, xray, awg1, awg3)
	edit(alice, all)
	receipt(alice, "acknowledged", a1, a3, xray, awg1, awg3)
	edit(alice, profileOnly, hostOnly)
	receipt(alice, "acknowledged", "", "")
	if !maps.Equal(peers(alice), original) {
		t.Fatal("revocation changed the reservations")
	}
	edit(alice, all)
	receipt(alice, "acknowledged", a1, a3, xray, awg1, awg3)
	if !maps.Equal(peers(alice), original) {
		t.Fatal("regrant replaced a peer")
	}

	// An old 200 only confirms the legacy operation. Keep this exact child
	// pending until the updated node confirms the full withdrawal.
	legacy.Store(true)
	edit(alice, profileOnly, hostOnly)
	waitWithdrawal := func(state string, wantV2 int) int64 {
		t.Helper()
		before := revisions[alice]
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) && ctx.Err() == nil {
			var jobID int64
			err := pool.QueryRow(ctx, `SELECT coalesce(max(id),0) FROM panel.river_job WHERE kind='membership_node'
				AND args->>'userId'=$1 AND args->>'nodeId'=$2 AND state='scheduled'
				AND metadata #>> '{output,state}' =$3`, alice.String(), node.String(), state).Scan(&jobID)
			if err != nil {
				t.Fatal("read legacy compatibility job:", err)
			}
			if jobID > 0 {
				var lastRemove, lastMiss int64
				mu.Lock()
				for rev, req := range seen {
					if rev <= before || req.user != alice {
						continue
					}
					if req.rejectedV2 != 0 {
						if req.rejectedV2 != wantV2 {
							mu.Unlock()
							t.Fatal("unexpected versioned reconciliation response")
						}
						lastMiss = max(lastMiss, rev)
						continue
					}
					if len(req.bindings) != 0 || req.ip1 != "" || req.ip3 != "" {
						mu.Unlock()
						t.Fatal("fallback endpoint received a grant instead of a full withdrawal")
					}
					lastRemove = max(lastRemove, rev)
				}
				mu.Unlock()
				if (lastMiss > 0) != (wantV2 != 0) || lastRemove <= lastMiss || lastRemove <= before {
					t.Fatal("agent did not receive the expected ordered withdrawal")
				}
				revisions[alice] = lastRemove
				return jobID
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("unconfirmed response incorrectly completed or lost the membership job")
		return 0
	}
	sameChild := func(jobID int64) {
		t.Helper()
		var completed bool
		err := pool.QueryRow(ctx, `SELECT state='completed' AND metadata #>> '{output,revision}'=$2 FROM panel.river_job WHERE id=$1`, jobID, fmt.Sprint(revisions[alice])).Scan(&completed)
		if err != nil || !completed {
			t.Fatal("updated node did not confirm the same saved child")
		}
	}
	revocation := waitWithdrawal("agent-unsupported", 0)
	legacy.Store(false)
	wake(alice)
	receipt(alice, "acknowledged", "", "")
	sameChild(revocation)
	// The old node has no v2 grant handler; it receives only an absolute
	// remove on v1. Its unmarked success cannot finish this positive grant.
	legacy.Store(true)
	edit(alice, all)
	regrant := waitWithdrawal("agent-unsupported", http.StatusNotFound)
	legacy.Store(false)
	wake(alice)
	receipt(alice, "acknowledged", a1, a3, xray, awg1, awg3)
	sameChild(regrant)
	// The upgraded agent detects an unavailable interface before applying
	// the mixed add. The subsequent marked remove is only an interim result.
	cannotCheck.Store(true)
	edit(alice, all)
	pendingCheck := waitWithdrawal("agent-unconfirmed", http.StatusServiceUnavailable)
	cannotCheck.Store(false)
	wake(alice)
	receipt(alice, "acknowledged", a1, a3, xray, awg1, awg3)
	sameChild(pendingCheck)
	if !maps.Equal(peers(alice), original) {
		t.Fatal("node upgrade replaced prepared peer addresses")
	}

	// The /30 contains a single client address. The independent /29 and
	// Xray binding must still be granted on the node while the job waits.
	edit(bob, all)
	receipt(bob, "awaiting-preparation", "", b3, xray, awg3)
	bob3 := peers(bob)
	if len(bob3) != 1 || bob3[awg3.profile].ip != b3 {
		t.Fatal("exhausted generation reserved an address or denied the other generation")
	}

	// An existing reservation in the profile prefix is insufficient when
	// the actual deployed interface has a different subnet.
	exec(`UPDATE profile_node_bindings SET overrides='{"subnet":"10.88.0.0/29"}' WHERE id=$1`, awg3.id)
	wake(bob)
	receipt(bob, "awaiting-preparation", "", "", xray)
	exec("UPDATE profile_node_bindings SET overrides='{}' WHERE id=$1", awg3.id)
	wake(bob)
	receipt(bob, "awaiting-preparation", "", b3, xray, awg3)
	if !maps.Equal(peers(bob), bob3) || !maps.Equal(peers(alice), original) {
		t.Fatal("an override or retry rewrote a reserved peer")
	}

	// Hold the exact row the reservation locks FOR SHARE. Expire the user
	// only after PostgreSQL confirms that the running job is blocked on us.
	waitBlocked, unlock := awgHoldProfile(t, ctx, pool, awg3.profile)
	defer unlock()
	edit(cara, ready)
	waitBlocked()
	exec(`UPDATE users SET expire_at=clock_timestamp()-interval '1 millisecond' WHERE id=$1`, cara)
	unlock()
	receipt(cara, "acknowledged", "", "")
	if len(peers(cara)) != 0 {
		t.Fatal("expiry while waiting for the profile committed an obsolete reservation")
	}

	// Give the next ordinary child just one attempt. Stop the real River
	// worker while its transaction is blocked and restart without an edit.
	// Both the job ID and the original membership must survive shutdown.
	exec(fmt.Sprintf(`CREATE FUNCTION panel.awg_last_attempt() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN NEW.max_attempts=1; RETURN NEW; END $$;
		CREATE TRIGGER awg_last_attempt BEFORE INSERT ON panel.river_job FOR EACH ROW
		WHEN(NEW.kind='membership_node' AND NEW.args->>'userId'='%s') EXECUTE FUNCTION panel.awg_last_attempt()`, cara))
	exec("UPDATE users SET expire_at=NULL WHERE id=$1", cara)
	waitBlocked, unlock = awgHoldProfile(t, ctx, pool, awg3.profile)
	defer unlock()
	edit(cara, ready)
	waitBlocked()
	var jobID int64
	err = pool.QueryRow(ctx, `SELECT id FROM panel.river_job WHERE kind='membership_node' AND
		args->>'userId'=$1 AND state='running' AND attempt=max_attempts AND max_attempts=1`, cara.String()).Scan(&jobID)
	if err != nil {
		t.Fatal("did not intercept the final River attempt:", err)
	}
	stopWorker()
	unlock()
	var live bool
	err = pool.QueryRow(ctx, `SELECT state IN ('scheduled','available','retryable') FROM panel.river_job WHERE id=$1`, jobID).Scan(&live)
	if err != nil || !live {
		t.Fatal("cancellation lost the final delivery attempt")
	}
	mu.Lock()
	for rev, req := range seen {
		if req.user == cara && rev > revisions[cara] {
			mu.Unlock()
			t.Fatal("interrupted attempt reached the agent before restart")
		}
	}
	mu.Unlock()
	if len(peers(cara)) != 0 {
		t.Fatal("interrupted attempt committed a reservation")
	}
	stopWorker = startWorker()
	receipt(cara, "acknowledged", "", "10.67.0.4", xray, awg3)
	var recovered bool
	err = pool.QueryRow(ctx, `SELECT state='completed' AND metadata#>>'{output,revision}'=$2
		FROM panel.river_job WHERE id=$1`, jobID, fmt.Sprint(revisions[cara])).Scan(&recovered)
	if err != nil || !recovered {
		t.Fatal("a replacement job masked the loss of the interrupted child")
	}
}

// awgHoldProfile lets the test act at the database wait rather than guessing
// when the asynchronous worker read eligibility. Unlock is safe to defer.
func awgHoldProfile(t *testing.T, ctx context.Context, pool *pgxpool.Pool, profile uuid.UUID) (wait, unlock func()) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal("begin profile lock:", err)
	}
	var pid int
	if err := tx.QueryRow(ctx, "SELECT pg_backend_pid() FROM profiles WHERE id=$1 FOR UPDATE", profile).Scan(&pid); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal("hold profile row:", err)
	}
	unlock = sync.OnceFunc(func() {
		if err := tx.Rollback(ctx); err != nil {
			t.Error("release profile:", err)
		}
	})
	return func() {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) && ctx.Err() == nil {
			var blocked bool
			err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity
				WHERE datname=current_database() AND query LIKE '-- name: LockAWGProfileSubnet%'
				AND $1::int=ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked)
			if err != nil {
				t.Fatal("observe profile waiter:", err)
			}
			if blocked {
				return
			}
			time.Sleep(8 * time.Millisecond)
		}
		t.Fatal("worker never waited on the held AWG profile")
	}, unlock
}

func awgMembershipTestDatabase(t *testing.T, ctx context.Context) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("MEMBERSHIP_AWG_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set dedicated loopback MEMBERSHIP_AWG_TEST_DATABASE_URL")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig.Database != "iceslab_awgworker_test" || !membershipJobsLoopback(cfg.ConnConfig.Host) {
		t.Fatal("expected dedicated loopback database iceslab_awgworker_test")
	}
	for _, fb := range cfg.ConnConfig.Fallbacks {
		if !membershipJobsLoopback(fb.Host) {
			t.Fatal("nonlocal database fallback")
		}
	}
	if shared := os.Getenv("PANEL_TEST_DATABASE_URL"); shared != "" {
		other, err := pgxpool.ParseConfig(shared)
		if err != nil || other.ConnConfig.Database == cfg.ConnConfig.Database && other.ConnConfig.Port == cfg.ConnConfig.Port {
			t.Fatal("AWG fixture requires its own database")
		}
	}
	const app = "iceslab-membership-awg-fixture"
	cfg.ConnConfig.RuntimeParams["application_name"] = app
	cfg.ConnConfig.RuntimeParams["search_path"] = "public"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("open test database")
	}
	t.Cleanup(pool.Close)
	guard, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal("acquire database fixture guard")
	}
	t.Cleanup(guard.Release)
	var ok, hasQueue bool
	if err := guard.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended('iceslab.membership.awg.fixture',0)),
		to_regclass('panel.river_job') IS NOT NULL`).Scan(&ok, &hasQueue); err != nil || !ok {
		t.Fatal("AWG fixture is busy")
	}
	if err := guard.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM users) AND NOT EXISTS(SELECT 1 FROM nodes)
		AND NOT EXISTS(SELECT 1 FROM amneziawg_peers) AND NOT EXISTS(SELECT 1 FROM keygen_ca)
		AND NOT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database()
			AND backend_type='client backend' AND application_name IS DISTINCT FROM $1)`, app).Scan(&ok); err != nil || !ok {
		t.Fatal("expected clean AWG fixture")
	}
	if hasQueue {
		if err := guard.QueryRow(ctx, "SELECT NOT EXISTS(SELECT 1 FROM panel.river_job)").Scan(&ok); err != nil || !ok {
			t.Fatal("expected an empty AWG test queue")
		}
	}
	return pool
}
