package parity_test

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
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

	provision "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

type entryJobCommand struct {
	UserID        uuid.UUID            `json:"userId"`
	Revision      int64                `json:"revision"`
	Add           *wire.AddUserRequest `json:"add"`
	ExpectedState string               `json:"expectedState"`
	Drawing       wire.EntryDrawing    `json:"drawing"`
	Digest        string               `json:"drawingDigest"`
}

type entryJobAgent struct {
	mu            sync.Mutex
	mode          string
	state, base   string
	bindings      []string
	ownsEntry     bool
	blockedAdds   []entryJobCommand
	directAdds    []entryJobCommand
	firstUser     uuid.UUID
	pending       chan struct{}
	release       chan struct{}
	fenced        map[uuid.UUID]int64
	grants        map[uuid.UUID][]string
	applied       []entryJobCommand
	rejected      []entryJobCommand
	removes       []entryJobCommand
	oldPreflights int
}

func (s *entryJobAgent) setMode(v string) { s.mu.Lock(); defer s.mu.Unlock(); s.mode = v }

func (s *entryJobAgent) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			t.Error("client not authenticated")
			http.Error(w, "client auth", http.StatusForbidden)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		switch {
		case r.URL.Path == "/entryRosterEpoch" && r.Method == http.MethodGet:
			// This synthetic agent supports entry edits but predates epoch reporting.
			http.NotFound(w, r)
		case r.URL.Path == "/entryDrawingState" && r.Method == "GET":
			if s.mode == "old" {
				s.oldPreflights++
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"mode": "legacy", "stateDigest": s.state})
		case r.URL.Path == "/reconcileUser" && r.Method == "POST":
			var c entryJobCommand
			if json.NewDecoder(r.Body).Decode(&c) != nil || c.Revision <= s.fenced[c.UserID] {
				t.Error("unscoped add or stale fallback after entry delivery")
				http.Error(w, "invalid fallback", http.StatusBadRequest)
				return
			}
			if c.Add == nil {
				delete(s.grants, c.UserID)
				s.removes = append(s.removes, c)
			} else {
				if c.Add.UserID != c.UserID.String() || c.Add.InboundIDs == nil || len(*c.Add.InboundIDs) == 0 {
					t.Error("non-scoped direct add")
					http.Error(w, "invalid scope", http.StatusBadRequest)
					return
				}
				if s.ownsEntry {
					s.blockedAdds = append(s.blockedAdds, c)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusConflict)
					_ = json.NewEncoder(w).Encode(map[string]string{"error": "ENTRY_STATE_CONFLICT"})
					return
				}
				s.grants[c.UserID] = slices.Clone(*c.Add.InboundIDs)
				s.directAdds = append(s.directAdds, c)
			}
			s.fenced[c.UserID] = c.Revision
			w.Header().Set("X-IceSlab-AWG-Check", "1")
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "userId": c.UserID, "revision": c.Revision})
		case r.URL.Path == "/reconcileEntryUser" && r.Method == "POST":
			var c entryJobCommand
			if json.NewDecoder(r.Body).Decode(&c) != nil || c.Add == nil || c.Add.InboundIDs == nil || !slices.Equal(*c.Add.InboundIDs, s.bindings) || c.UserID.String() != c.Add.UserID || c.Drawing.Mode != "legacy" || c.Drawing.BaseDigest != s.base {
				t.Error("unexpected user, scope or base in compound command")
				http.Error(w, "invalid compound", http.StatusBadRequest)
				return
			}
			digest, err := wire.EntryDrawingDigest(c.Drawing)
			if err != nil || digest != c.Digest {
				t.Error("invalid canonical digest")
				http.Error(w, "digest", http.StatusBadRequest)
				return
			}
			if c.UserID == s.firstUser && len(s.applied) == 0 {
				// Let the other user's writer commit after the first drawing was rendered.
				s.mu.Unlock()
				select {
				case s.pending <- struct{}{}:
				default:
				}
				select {
				case <-s.release:
				case <-r.Context().Done():
				}
				s.mu.Lock()
			}
			if s.mode == "conflict" {
				// A full push changes the CAS token between the worker's GET and its POST.
				s.state = entryJobState("synthetic-full-push")
			}
			if c.ExpectedState != s.state || c.Revision <= s.fenced[c.UserID] {
				s.rejected = append(s.rejected, c)
				http.Error(w, "state changed", http.StatusConflict)
				return
			}
			s.applied = append(s.applied, c)
			s.fenced[c.UserID] = c.Revision
			s.grants[c.UserID] = slices.Clone(*c.Add.InboundIDs)
			s.state = entryJobState(fmt.Sprint(c.Revision, c.Digest))
			if s.mode == "wrong-ack" {
				digest = strings.Repeat("0", 64)
			}
			w.Header().Set("X-IceSlab-AWG-Check", "1")
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "userId": c.UserID, "revision": c.Revision, "drawingDigest": digest})
		default:
			t.Error("unexpected node route")
			http.NotFound(w, r)
		}
	}
}

func entryJobState(value string) string {
	h := sha256.Sum256([]byte(value))
	return hex.EncodeToString(h[:])
}

func assertEntryJobRoutes(t *testing.T, c entryJobCommand, wantTrap string, want1, want2 []string) {
	t.Helper()
	var rules []struct {
		Route    string   `json:"vlessRoute"`
		Outbound string   `json:"outboundTag"`
		Users    []string `json:"user"`
	}
	if err := json.Unmarshal(c.Drawing.RoutingRules, &rules); err != nil || len(rules) == 0 {
		t.Fatal("missing entry rules")
	}
	last := rules[len(rules)-1]
	if last.Outbound != "blocked" || last.Route != wantTrap || last.Users != nil {
		t.Fatalf("missing closed-entry trap: outbound %q, tags %q, user-scoped %t", last.Outbound, last.Route, last.Users != nil)
	}
	seen := map[string]bool{}
	for _, r := range rules[:len(rules)-1] {
		if r.Route == "" {
			continue
		}
		for _, tag := range strings.Split(r.Route, ",") {
			want, ok := map[string][]string{"1": want1, "2": want2}[tag]
			if !ok || seen[tag] || r.Outbound == "blocked" || !slices.Equal(r.Users, want) {
				t.Fatalf("unexpected user list for tag %s", tag)
			}
			seen[tag] = true
		}
	}
	if len(seen) != 2 {
		t.Fatal("missing route allowlist")
	}
}

func TestMembershipEntryJobDrawing(t *testing.T) {
	dsn := os.Getenv("MEMBERSHIP_ENTRY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("needs a dedicated loopback iceslab_entryworker_test database")
	}
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil || config.ConnConfig.Database != "iceslab_entryworker_test" || !membershipJobsLoopback(config.ConnConfig.Host) {
		t.Fatal("expected dedicated entry-worker database")
	}
	for _, fallback := range config.ConnConfig.Fallbacks {
		if !membershipJobsLoopback(fallback.Host) {
			t.Fatal("expected loopback database")
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal("open entry-worker database")
	}
	defer pool.Close()
	var empty bool
	if err = pool.QueryRow(ctx, "select current_database()='iceslab_entryworker_test' and not exists(select from nodes) and not exists(select from users) and not exists(select from keygen_ca)").Scan(&empty); err != nil || !empty {
		t.Fatal("dedicated entry-worker database is not empty")
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err = membership.Migrate(ctx, pool, logger); err != nil {
		t.Fatal(err)
	}
	if err = pool.QueryRow(ctx, "select not exists(select from panel.river_job)").Scan(&empty); err != nil || !empty {
		t.Fatal("expected fresh test queue")
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, e := pool.Exec(ctx, sql, args...); e != nil {
			t.Fatal(e)
		}
	}
	a, b, node, exit1, exit2 := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	g1, g2, p, binding, cascade, pos, d1, d2 := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	extraBinding, retainedHost, narrowGroup := uuid.New(), uuid.New(), uuid.New()
	fullScope := []string{binding.String(), extraBinding.String()}
	slices.Sort(fullScope)
	ca, k, caPEM, _ := jobCert(t, nil, nil, 1, 0)
	_, _, serverPEM, serverKey := jobCert(t, ca, k, 2, x509.ExtKeyUsageServerAuth)
	_, _, clientPEM, clientKey := jobCert(t, ca, k, 3, x509.ExtKeyUsageClientAuth)
	defer func() {
		clean, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		for _, q := range []struct {
			sql  string
			args any
		}{
			{"delete from panel.river_job where args->>'userId'=any($1::text[])", []string{a.String(), b.String()}},
			// The private queue was empty at setup and the worker is stopped.
			// Sweeps have empty args. Only this test's entry can own a probe.
			{`delete from panel.river_job where queue='memberships_entry_roster'
				and ((kind='membership_entry_roster_sweep' and args='{}'::jsonb)
				or (kind='membership_entry_roster_probe' and args->>'nodeId'=$1))`, node.String()},
			{"delete from users where id=any($1)", []uuid.UUID{a, b}},
			{"delete from groups where id=any($1)", []uuid.UUID{g1, g2, narrowGroup}},
			{"delete from cascades where id=$1", cascade}, {"delete from profiles where id=$1", p},
			{"delete from nodes where id=any($1)", []uuid.UUID{node, exit1, exit2}},
			{"delete from keygen_ca where id=1 and cert_pem=$1", string(caPEM)},
		} {
			if _, e := pool.Exec(clean, q.sql, q.args); e != nil {
				t.Error("cleanup entry-worker fixture", e)
			}
		}
	}()
	exec("insert into keygen_ca(id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem) values(1,$1,'unused',$2,$3)", string(caPEM), string(clientPEM), string(clientKey))
	agent := &entryJobAgent{state: entryJobState("initial"), bindings: fullScope, ownsEntry: true, firstUser: a, pending: make(chan struct{}, 1), release: make(chan struct{}), fenced: map[uuid.UUID]int64{}, grants: map[uuid.UUID][]string{}}
	entry := jobAgent(t, ca, serverPEM, serverKey, agent.handler(t))
	defer entry.Close()
	// Exits serve no direct binding, but participate in the real worker fanout.
	exitHandler := func(w http.ResponseWriter, r *http.Request) {
		var c entryJobCommand
		if r.URL.Path != "/reconcileUser" || json.NewDecoder(r.Body).Decode(&c) != nil || c.Add != nil {
			t.Error("invalid exit command")
			http.Error(w, "unexpected command", http.StatusBadRequest)
			return
		}
		w.Header().Set("X-IceSlab-AWG-Check", "1")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "userId": c.UserID, "revision": c.Revision})
	}
	left := jobAgent(t, ca, serverPEM, serverKey, exitHandler)
	defer left.Close()
	right := jobAgent(t, ca, serverPEM, serverKey, exitHandler)
	defer right.Close()
	for _, n := range []struct {
		id      uuid.UUID
		address string
	}{{node, entry.Listener.Addr().String()}, {exit1, left.Listener.Addr().String()}, {exit2, right.Listener.Addr().String()}} {
		exec("insert into nodes(id,name,address,status,heartbeat_secret,updated_at) values($1,$2,$3,'online','fixture',now())", n.id, n.id.String(), n.address)
	}
	exec("update nodes set last_inbound_sync_at=now(),desired_revision=4,applied_revision=4 where id=$1", node)
	exec("insert into cascades(id,name,enabled,auto_profile,updated_at) values($1,'entry-test',true,false,now())", cascade)
	exec("insert into cascade_positions(id,cascade_id,position,entry_protocol) values($1,$2,0,'xray')", pos, cascade)
	exec("insert into cascade_position_nodes(position_id,node_id) values($1,$2)", pos, node)
	for i, side := range []struct{ d, n, g uuid.UUID }{{d1, exit1, g1}, {d2, exit2, g2}} {
		exec("insert into cascade_directions(id,cascade_id,tag) values($1,$2,$3)", side.d, cascade, i+1)
		exec("insert into cascade_direction_nodes(direction_id,node_id) values($1,$2)", side.d, side.n)
		exec(`insert into cascade_links(id,cascade_id,from_node_id,to_node_id,direction_tag,protocol,config,port) values($1,$2,$3,$4,$5,'shadowsocks','{"protocol":"shadowsocks","port":24000,"psk":"fixture","method":"aes-128-gcm"}',24000)`, uuid.New(), cascade, node, side.n, i+1)
		exec("insert into groups(id,name,updated_at) values($1,$2,now())", side.g, side.g.String())
		exec("insert into group_cascade_exits(group_id,cascade_id,direction_id) values($1,$2,$3)", side.g, cascade, side.d)
	}
	exec("insert into profiles(id,name,protocol,config) values($1,'xray','xray','{}')", p)
	exec("insert into profile_node_bindings(id,profile_id,node_id,port,transport) values($1,$2,$3,443,'tcp')", binding, p, node)
	exec("insert into profile_node_bindings(id,profile_id,node_id,port,transport) values($1,$2,$3,444,'tcp')", extraBinding, p, node)
	exec("insert into hosts(id,binding_id,updated_at) values($1,$2,now()),($3,$4,now())", retainedHost, binding, uuid.New(), extraBinding)
	exec("insert into groups(id,name,updated_at) values($1,'handback-narrow',now())", narrowGroup)
	exec("insert into group_profiles(group_id,profile_id) values($1,$2)", narrowGroup, p)
	exec("insert into group_hosts(group_id,host_id) values($1,$2)", narrowGroup, retainedHost)
	exec("insert into group_profiles(group_id,profile_id) values($1,$3),($2,$3)", g1, g2, p)
	for _, id := range []uuid.UUID{a, b} {
		exec(`insert into users(id,short_id,username,status,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at) values($1,$2,$3,'active',$3,'fixture','fixture','fixture','fixture',$4,now())`, id, id.String()[:8], id.String(), uuid.New())
	}
	exec("insert into group_members(group_id,user_id) values($1,$2)", g2, b)
	// The synthetic agent starts with the node's corresponding base topology.
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		d, e := provision.NewEntryDrawings(tx).Of(ctx, node, time.Now())
		if e != nil {
			return e
		}
		if d == nil {
			return fmt.Errorf("missing synthetic V4 drawing")
		}
		agent.base = d.BaseDigest
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// A Prisma-deployed database has a built-in policy that a bare schema
	// may lack. Neither synthetic squad grants any policy variant. Require
	// the final deny to cover both exits of every installed policy.
	var policyOrdinals []int32
	if err := pool.QueryRow(ctx, `SELECT ARRAY(SELECT ordinal FROM route_policies ORDER BY ordinal)`).Scan(&policyOrdinals); err != nil {
		t.Fatal(err)
	}
	protectedTags := []string{"1", "2"}
	for _, ordinal := range policyOrdinals {
		protectedTags = append(protectedTags, fmt.Sprint(256*ordinal+1), fmt.Sprint(256*ordinal+2))
	}
	wantTrap := strings.Join(protectedTags, ",")
	queue, err := membership.NewQueue(pool, logger)
	if err != nil {
		t.Fatal(err)
	}
	writer := users.NewMembershipWriter(pool, queue)
	edit := func(id uuid.UUID, groups ...uuid.UUID) {
		t.Helper()
		if _, e := writer.ReplaceMembership(ctx, id, groups); e != nil {
			t.Fatal(e)
		}
	}
	worker, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- membership.Run(worker, pool, logger) }()
	unblock := sync.OnceFunc(func() { close(agent.release) })
	defer func() {
		unblock()
		stop()
		select {
		case e := <-done:
			if e != nil {
				t.Error(e)
			}
		case <-time.After(16 * time.Second):
			t.Error("worker did not stop")
		}
	}()
	wait := func(sql string, args ...any) {
		t.Helper()
		wait, stop := context.WithTimeout(ctx, 18*time.Second)
		defer stop()
		for {
			var ok bool
			if e := pool.QueryRow(wait, sql, args...).Scan(&ok); e != nil {
				t.Fatalf("entry worker did not reach expected state: %v", e)
			}
			if ok {
				return
			}
			select {
			case <-wait.Done():
				t.Fatal("entry worker state timeout")
			case <-time.After(30 * time.Millisecond):
			}
		}
	}
	edit(a, g1)
	select {
	case <-agent.pending:
	case <-time.After(15 * time.Second):
		t.Fatal("first compound command did not reach the agent")
	}
	edit(b, g1, g2)
	// B committed while A was still transmitting the previous complete ACL.
	wait(`select exists(select from panel.river_job where args->>'userId'=$1 and args->>'nodeId'=$2 and (metadata->>'snoozes')::int>0)`, b.String(), node.String())
	unblock()
	wait(`select count(*)=2 from panel.river_job where kind='membership_node' and args->>'nodeId'=$1 and state='completed' and metadata#>>'{output,state}'='acknowledged'`, node.String())
	both := []string{a.String(), b.String()}
	slices.Sort(both)
	agent.mu.Lock()
	initial := slices.Clone(agent.applied)
	agent.mu.Unlock()
	if len(initial) != 2 || initial[0].UserID != a || initial[1].UserID != b || initial[1].ExpectedState != entryJobState(fmt.Sprint(initial[0].Revision, initial[0].Digest)) {
		t.Fatal("competing users did not serialize on the same entry state")
	}
	assertEntryJobRoutes(t, initial[0], wantTrap, []string{a.String()}, []string{b.String()})
	assertEntryJobRoutes(t, initial[1], wantTrap, both, []string{b.String()})
	for _, c := range initial {
		wait(`select exists(select from panel.river_job where args->>'userId'=$1 and args->>'nodeId'=$2 and state='completed' and metadata#>>'{output,drawingDigest}'=$3 and (metadata#>>'{output,revision}')::bigint=$4)`, c.UserID.String(), node.String(), c.Digest, c.Revision)
	}

	agent.setMode("conflict")
	edit(a, g2)
	const pending = `select exists(select from panel.river_job where args->>'userId'=$1 and args->>'nodeId'=$2 and state='scheduled' and attempt=0 and metadata#>>'{output,state}'='awaiting-preparation' and metadata#>>'{output,awaiting}'='needs-cascade-push' and metadata#>>'{output,action}'='remove' and (metadata#>>'{output,revision}')::bigint>$3)`
	wait(pending, a.String(), node.String(), initial[1].Revision)
	agent.mu.Lock()
	rejections := slices.Clone(agent.rejected)
	removes := slices.Clone(agent.removes)
	neighbor := len(agent.grants[b]) > 0
	allowed := len(agent.grants[a]) > 0
	agent.mu.Unlock()
	if len(rejections) != 1 || len(removes) != 1 || rejections[0].UserID != a || removes[0].UserID != a || removes[0].Revision <= rejections[0].Revision || !neighbor || allowed {
		t.Fatal("CAS conflict did not withdraw just the affected subscriber with a fresh fence")
	}
	var child int64
	if err = pool.QueryRow(ctx, "select id from panel.river_job where args->>'userId'=$1 and args->>'nodeId'=$2 and state='scheduled'", a.String(), node.String()).Scan(&child); err != nil {
		t.Fatal(err)
	}
	retry := func(mode string) {
		agent.setMode(mode)
		exec("update panel.river_job set scheduled_at=now() where id=$1 and state='scheduled'", child)
	}
	retry("old")
	wait(pending, a.String(), node.String(), removes[0].Revision)
	agent.mu.Lock()
	old := agent.oldPreflights
	oldCount := len(agent.rejected)
	removedAgain := slices.Clone(agent.removes)
	agent.mu.Unlock()
	if old != 1 || oldCount != 1 || len(removedAgain) != 2 || removedAgain[1].Revision <= removes[0].Revision {
		t.Fatal("old entry API incorrectly completed or reused the remove")
	}
	retry("wrong-ack")
	wait(pending, a.String(), node.String(), removedAgain[1].Revision)
	agent.mu.Lock()
	interim := slices.Clone(agent.applied)
	withdrawn := slices.Clone(agent.removes)
	allowed = len(agent.grants[a]) > 0
	neighbor = len(agent.grants[b]) > 0
	agent.mu.Unlock()
	if len(interim) != 3 || len(withdrawn) != 3 || withdrawn[2].Revision <= interim[2].Revision || allowed || !neighbor {
		t.Fatal("a wrong digest ACK was accepted, or failed to fence the ambiguous grant")
	}
	retry("ok")
	wait(`select exists(select from panel.river_job where id=$1 and state='completed' and metadata#>>'{output,state}'='acknowledged' and metadata#>>'{output,action}'='add' and (metadata#>>'{output,revision}')::bigint>$2)`, child, withdrawn[2].Revision)
	agent.mu.Lock()
	final := slices.Clone(agent.applied)
	allowed = len(agent.grants[a]) > 0
	neighbor = len(agent.grants[b]) > 0
	agent.mu.Unlock()
	if len(final) != 4 || !allowed || !neighbor {
		t.Fatal("same child failed to recover current grants")
	}
	assertEntryJobRoutes(t, final[3], wantTrap, []string{b.String()}, both)
	wait(`select (metadata#>>'{output,drawingDigest}'=$2 and (metadata#>>'{output,revision}')::bigint=$3) from panel.river_job where id=$1`, child, final[3].Digest, final[3].Revision)

	// The database has switched the entry back to direct operation, but the
	// agent still owns the old ACL. A direct replacement must first withdraw
	// the previous two bindings if the live owner rejects the narrower add.
	agent.mu.Lock()
	priorA, priorB := slices.Clone(agent.grants[a]), slices.Clone(agent.grants[b])
	agent.mu.Unlock()
	if !slices.Equal(priorA, fullScope) || !slices.Equal(priorB, fullScope) {
		t.Fatal("fixture did not establish both binding grants")
	}
	exec("update cascades set enabled=false where id=$1", cascade)
	edit(a, narrowGroup)
	wait(pending, a.String(), node.String(), final[3].Revision)
	var handbackChild, withdrawRevision int64
	if err = pool.QueryRow(ctx, `select id,(metadata#>>'{output,revision}')::bigint from panel.river_job
		where kind='membership_node' and args->>'userId'=$1 and args->>'nodeId'=$2 and id>$3 and state='scheduled'
		and attempt=0 and metadata#>>'{output,action}'='remove'`, a.String(), node.String(), child).Scan(&handbackChild, &withdrawRevision); err != nil {
		t.Fatal(err)
	}
	agent.mu.Lock()
	blockedAdds := slices.Clone(agent.blockedAdds)
	removed := slices.Clone(agent.removes)
	remainingA, remainingB := slices.Clone(agent.grants[a]), slices.Clone(agent.grants[b])
	agent.mu.Unlock()
	narrowScope := []string{binding.String()}
	if len(blockedAdds) != 1 || blockedAdds[0].UserID != a || !slices.Equal(*blockedAdds[0].Add.InboundIDs, narrowScope) {
		t.Fatal("panel did not recompute the narrower scope from the disabled cascade and new squad")
	}
	if len(removed) != 4 || removed[3].UserID != a || removed[3].Add != nil || removed[3].Revision != withdrawRevision || withdrawRevision <= blockedAdds[0].Revision || len(remainingA) != 0 || !slices.Equal(remainingB, fullScope) {
		t.Fatal("owner conflict did not fence the rejected add and withdraw both former bindings")
	}
	// Simulate the full-push owner completing handback, then let the same
	// scheduled River child reread the database and apply the current grant.
	agent.mu.Lock()
	agent.ownsEntry = false
	agent.mu.Unlock()
	exec("update panel.river_job set scheduled_at=now() where id=$1 and state='scheduled'", handbackChild)
	wait(`select exists(select from panel.river_job where id=$1 and state='completed' and metadata#>>'{output,state}'='acknowledged'
		and metadata#>>'{output,action}'='add' and (metadata#>>'{output,revision}')::bigint>$2)`, handbackChild, withdrawRevision)
	agent.mu.Lock()
	appliedDirect := slices.Clone(agent.directAdds)
	remainingA, remainingB = slices.Clone(agent.grants[a]), slices.Clone(agent.grants[b])
	agent.mu.Unlock()
	if len(appliedDirect) != 1 || appliedDirect[0].UserID != a || appliedDirect[0].Revision <= withdrawRevision || !slices.Equal(remainingA, narrowScope) || !slices.Equal(remainingB, fullScope) {
		t.Fatal("handback failed to apply just the retained binding without changing the other user's grant")
	}
	wait(`select (metadata#>>'{output,revision}')::bigint=$2 from panel.river_job where id=$1`, handbackChild, appliedDirect[0].Revision)

}
