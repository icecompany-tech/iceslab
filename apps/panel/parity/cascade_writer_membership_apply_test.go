package parity_test

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	cascades "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// TestCascadeWriterMembershipApply exercises the missing seam between the
// topology writer and the real inbound worker. The update changes A->B into
// A->C; B must receive a clearing render even though it is no longer a member.
func TestCascadeWriterMembershipApply(t *testing.T) {
	dsn := os.Getenv("CASCADE_APPLY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set the dedicated loopback CASCADE_APPLY_TEST_DATABASE_URL")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Database != "iceslab_cascade_apply_test" || len(cfg.ConnConfig.Fallbacks) != 0 {
		t.Fatal("expected a dedicated loopback PostgreSQL fixture")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
	defer cancel()
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("open cascade membership fixture")
	}
	defer db.Close()
	guard, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal("acquire cascade fixture guard")
	}
	defer guard.Release()
	var empty bool
	if err := guard.QueryRow(ctx, "SELECT pg_try_advisory_lock(hashtextextended('iceslab.membership.jobs.fixture',0))").Scan(&empty); err != nil || !empty {
		t.Fatal("could not reserve cascade writer fixture")
	}
	defer func() {
		_, _ = guard.Exec(context.Background(), "SELECT pg_advisory_unlock(hashtextextended('iceslab.membership.jobs.fixture',0))")
	}()
	if err := guard.QueryRow(ctx, `SELECT current_database()='iceslab_cascade_apply_test' AND NOT EXISTS(SELECT FROM pg_stat_activity WHERE datname=current_database() AND pid<>pg_backend_pid() AND backend_type='client backend') AND NOT EXISTS(SELECT FROM users) AND NOT EXISTS(SELECT FROM nodes) AND NOT EXISTS(SELECT FROM cascades) AND NOT EXISTS(SELECT FROM keygen_ca) AND NOT EXISTS(SELECT FROM panel.river_job)`).Scan(&empty); err != nil || !empty {
		t.Fatal("fixture is not a dedicated empty database")
	}
	// Entry rendering reads the seeded Geo policy even without group grants.
	_, _, cleanupGeo := seedMinimalVerifiedGeoFixtures(t, db)
	defer cleanupGeo()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := membership.Migrate(ctx, db, logger); err != nil {
		t.Fatal("migrate River")
	}
	ca, signer, caPEM, _ := jobCert(t, nil, nil, 91, 0)
	_, _, serverAPEM, serverAKey := jobCert(t, ca, signer, 92, x509.ExtKeyUsageServerAuth)
	_, _, serverBPEM, serverBKey := jobCert(t, ca, signer, 93, x509.ExtKeyUsageServerAuth)
	_, _, serverCPEM, serverCKey := jobCert(t, ca, signer, 94, x509.ExtKeyUsageServerAuth)
	_, _, clientPEM, clientKey := jobCert(t, ca, signer, 95, x509.ExtKeyUsageClientAuth)
	a, b, c, user, group := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	profileA, profileB, profileC := uuid.New(), uuid.New(), uuid.New()
	bindingA, bindingB, bindingC := uuid.New(), uuid.New(), uuid.New()
	cascade, position, direction := uuid.New(), uuid.New(), uuid.New()
	capA := &cascadeApplyCapture{geo: true, assets: make(map[string]cascadeAsset)}
	capB := &cascadeApplyCapture{geo: true, assets: make(map[string]cascadeAsset)}
	capC := &cascadeApplyCapture{geo: true, assets: make(map[string]cascadeAsset)}
	agentA := jobAgent(t, ca, serverAPEM, serverAKey, capA.handler(t))
	agentB := jobAgent(t, ca, serverBPEM, serverBKey, capB.handler(t))
	agentC := jobAgent(t, ca, serverCPEM, serverCKey, capC.handler(t))
	defer agentA.Close()
	defer agentB.Close()
	defer agentC.Close()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("cascade writer fixture SQL: %v", err)
		}
	}
	defer func() {
		clean, stop := context.WithTimeout(context.Background(), 8*time.Second)
		defer stop()
		for _, stmt := range []struct {
			sql  string
			args []any
		}{
			{"DELETE FROM panel.river_job WHERE kind='membership_entry_roster_sweep'", nil},
			{"DELETE FROM panel.river_job WHERE args->>'nodeId'=ANY($1::text[])", []any{[]string{a.String(), b.String(), c.String()}}},
			{"DELETE FROM cascades WHERE id=$1", []any{cascade}},
			{"DELETE FROM profiles WHERE id=ANY($1::uuid[])", []any{[]uuid.UUID{profileA, profileB, profileC}}},
			{"DELETE FROM nodes WHERE id=ANY($1::uuid[])", []any{[]uuid.UUID{a, b, c}}},
			{"DELETE FROM users WHERE id=$1", []any{user}},
			{"DELETE FROM groups WHERE id=$1", []any{group}},
			{"DELETE FROM keygen_ca WHERE id=1 AND cert_pem=$1", []any{string(caPEM)}},
		} {
			if _, err := db.Exec(clean, stmt.sql, stmt.args...); err != nil {
				t.Errorf("cascade writer fixture cleanup failed")
			}
		}
	}()
	exec("INSERT INTO keygen_ca(id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem) VALUES(1,$1,'fixture',$2,$3)", string(caPEM), string(clientPEM), string(clientKey))
	exec("INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,'writer-a',$2,'online','fixture',now()),($3,'writer-b',$4,'online','fixture',now()),($5,'writer-c',$6,'online','fixture',now())", a, agentA.Listener.Addr().String(), b, agentB.Listener.Addr().String(), c, agentC.Listener.Addr().String())
	exec("INSERT INTO users(id,short_id,username,status,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at) VALUES($1,$2,$2,'active',$2,'fixture','fixture','fixture','fixture',gen_random_uuid(),now())", user, user.String()[:8])
	exec("INSERT INTO groups(id,name,updated_at) VALUES($1,'writer-group',now())", group)
	exec("INSERT INTO group_members(group_id,user_id) VALUES($1,$2)", group, user)
	exec("INSERT INTO profiles(id,name,protocol,config) VALUES($1,'writer-a-profile','xray','{}'),($2,'writer-b-profile','xray','{}'),($3,'writer-c-profile','xray','{}')", profileA, profileB, profileC)
	exec("INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES($1,$2,$3,15443,'tcp'),($4,$5,$6,15444,'tcp'),($7,$8,$9,15445,'tcp')", bindingA, profileA, a, bindingB, profileB, b, bindingC, profileC, c)
	exec("INSERT INTO hosts(id,binding_id,updated_at) VALUES(gen_random_uuid(),$1,now()),(gen_random_uuid(),$2,now()),(gen_random_uuid(),$3,now())", bindingA, bindingB, bindingC)
	exec("INSERT INTO group_profiles(group_id,profile_id) VALUES($1,$2),($1,$3),($1,$4)", group, profileA, profileB, profileC)
	exec("INSERT INTO cascades(id,name,enabled,updated_at) VALUES($1,'writer-cascade',true,now())", cascade)
	exec("INSERT INTO cascade_positions(id,cascade_id,position,entry_protocol) VALUES($1,$2,0,'xray')", position, cascade)
	exec("INSERT INTO cascade_position_nodes(position_id,node_id) VALUES($1,$2)", position, a)
	exec("INSERT INTO cascade_directions(id,cascade_id,tag) VALUES($1,$2,1)", direction, cascade)
	exec("INSERT INTO cascade_direction_nodes(direction_id,node_id) VALUES($1,$2)", direction, b)
	exec(`INSERT INTO cascade_links(id,cascade_id,from_node_id,to_node_id,direction_tag,protocol,config,port)
VALUES(gen_random_uuid(),$1,$2,$3,1,'shadowsocks','{"protocol":"shadowsocks","port":24100,"psk":"fixture","method":"aes-128-gcm"}',24100)`, cascade, a, b)
	queue, err := membership.NewQueue(db, logger)
	if err != nil {
		t.Fatal("create membership queue")
	}
	workerCtx, stopWorker := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- membership.Run(workerCtx, db, logger) }()
	defer func() {
		stopWorker()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("stop membership worker: %v", err)
			}
		case <-time.After(16 * time.Second):
			t.Error("membership worker did not stop")
		}
	}()
	waitApplied := func(want map[uuid.UUID]int64) bool {
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			all := true
			for id, revision := range want {
				var applied bool
				if err := db.QueryRow(ctx, `SELECT desired_revision=$2 AND applied_revision=$2 AND last_inbound_sync_error IS NULL
AND EXISTS (SELECT FROM panel.river_job j WHERE j.kind='apply_node_inbounds' AND j.args->>'nodeId'=n.id::text AND j.args->>'requestedRevision'=$2::text AND j.state='completed' AND j.metadata#>>'{output,state}'='acknowledged')
FROM nodes n WHERE n.id=$1`, id, revision).Scan(&applied); err != nil {
					t.Fatal(err)
				}
				if !applied {
					all = false
					break
				}
			}
			if all {
				return true
			}
			time.Sleep(75 * time.Millisecond)
		}
		return false
	}
	for _, id := range []uuid.UUID{a, b} {
		if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error { return queue.EnqueueInboundSync(ctx, tx, id) }); err != nil {
			t.Fatal("enqueue initial cascade delivery")
		}
	}
	if !waitApplied(map[uuid.UUID]int64{a: 1, b: 1}) {
		t.Fatal("initial A->B delivery did not acknowledge")
	}
	var initialB wire.ApplyInboundsRequest
	if err := json.Unmarshal(capB.latest(), &initialB); err != nil || initialB.Cascade == nil {
		t.Fatal("initial B render did not contain the cascade")
	}
	writer := cascades.NewWriter(db, cascades.WriterDependencies{Effects: queue})
	entry, link := "xray", "shadowsocks"
	update := input.Update{
		PositionsSet:  true,
		DirectionsSet: true,
		Create: input.Create{
			Positions:  []input.Position{{NodeIDs: []uuid.UUID{a}, Position: 0, EntryProtocol: &entry, LinkProtocol: &link}},
			Directions: []input.Direction{{ID: &direction, NodeIDs: []uuid.UUID{c}}},
		},
	}
	if err := writer.UpdateFields(ctx, cascade, update); err != nil {
		class := "wrapped"
		var capability *cascades.CapabilityError
		var ports *cascades.LinkPortInUseError
		switch {
		case errors.Is(err, cascades.ErrInvalidWrite):
			class = "invalid-write"
		case errors.Is(err, cascades.ErrNoRow):
			class = "missing-row"
		case errors.As(err, &capability):
			class = "capability"
		case errors.As(err, &ports):
			class = "link-port-conflict"
		}
		t.Fatalf("update cascade topology refused (%s, %T)", class, err)
	}
	if !waitApplied(map[uuid.UUID]int64{a: 2, b: 2, c: 1}) || capA.latest() == nil || capB.latest() == nil || capC.latest() == nil {
		for label, id := range map[string]uuid.UUID{"A": a, "B": b, "C": c} {
			var desired, applied int64
			var code string
			if err := db.QueryRow(ctx, "SELECT desired_revision, applied_revision, COALESCE(last_inbound_sync_error->>'code','') FROM nodes WHERE id=$1", id).Scan(&desired, &applied, &code); err == nil {
				t.Logf("node %s desired=%d applied=%d error code=%s", label, desired, applied, code)
			}
		}
		t.Fatal("writer topology revision did not apply to all three nodes")
	}
	var links int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM cascade_links WHERE cascade_id=$1 AND from_node_id=$2 AND to_node_id=$3", cascade, a, c).Scan(&links); err != nil || links != 1 {
		t.Fatal("updated cascade link A->C missing")
	}
	if err := db.QueryRow(ctx, "SELECT count(*) FROM cascade_links WHERE cascade_id=$1 AND from_node_id=$2 AND to_node_id=$3", cascade, a, b).Scan(&links); err != nil || links != 0 {
		t.Fatal("removed cascade link A->B remains")
	}
	var bindingCount int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM profile_node_bindings WHERE id=$1 AND profile_id=$2 AND node_id=$3", bindingB, profileB, b).Scan(&bindingCount); err != nil || bindingCount != 1 {
		t.Fatal("ordinary binding on removed node B was not preserved")
	}
	for name, body := range map[string][]byte{"A": capA.latest(), "B": capB.latest(), "C": capC.latest()} {
		var req wire.ApplyInboundsRequest
		if err := json.Unmarshal(body, &req); err != nil {
			t.Fatalf("decode %s apply request: %v", name, err)
		}
		if name == "B" && (len(req.Inbounds) != 1 || req.Inbounds[0].ID != bindingB.String()) {
			t.Fatal("clearing push did not preserve the ordinary binding on B")
		}
		if name == "B" && req.Cascade != nil {
			t.Fatal("removed node B retained cascade fragment")
		}
		if (name == "A" || name == "C") && req.Cascade == nil {
			t.Fatalf("active node %s lost cascade fragment", name)
		}
	}
}
