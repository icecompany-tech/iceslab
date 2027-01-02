package parity_test

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/app"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	provision "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract/linkmaterial"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TestGREActivationStandGateAndMTLSReadiness drives the real operator HTTP
// stand and real mTLS UserTransport against synthetic loopback agents. The
// production gate remains the source of truth: the default test proves the
// fail-closed path, while an external candidate with the gate enabled runs
// the same real worker/reconcile path to durable activation.
func TestGREActivationStandGateAndMTLSReadiness(t *testing.T) {
	dsn := os.Getenv("ICESLAB_GRE_ACTIVATION_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a dedicated migrated ICESLAB_GRE_ACTIVATION_TEST_DATABASE_URL")
	}
	if !greActivationDatabaseAllowed(dsn) {
		t.Fatal("requires loopback iceslab_gre_activation_test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	t.Cleanup(cancel)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open GRE activation database: ", err)
	}
	t.Cleanup(db.Close)
	greActivationAssertPreBootstrap(t, ctx, db)
	if err := schema.BootstrapStand(ctx, dsn, os.DirFS(filepath.Join("..", "db", "migrations")), logger); err != nil {
		t.Fatal("bootstrap stand schema: ", err)
	}
	greActivationAssertFresh(t, ctx, db)

	pki := greR2NewPKI(t)
	left := newGREActivationAgent(t, pki, true)
	right := newGREActivationAgent(t, pki, true)
	hyEntry := newGREActivationAgent(t, pki, true)
	hyExit := newGREActivationAgent(t, pki, true)
	wrongReady := newGREActivationAgent(t, pki, false)
	released := newGREActivationAgent(t, pki, true)
	legacy := newGREActivationAgent(t, pki, true)
	legacy.renewal.Store(false)
	legacy.multi.Store(false)
	released.released.Store(true)
	for _, agent := range []*greActivationAgent{left, right, wrongReady, released, legacy, hyEntry, hyExit} {
		t.Cleanup(agent.Close)
	}
	admin, fullToken, readToken := greActivationSeed(t, ctx, db, pki, left, right, wrongReady, released, legacy, hyEntry, hyExit)
	t.Cleanup(func() {
		clean, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		_, _ = db.Exec(clean, "DELETE FROM panel.river_job WHERE args->>'nodeId'=ANY($1::text[])", []string{left.node.String(), right.node.String(), wrongReady.node.String(), released.node.String(), legacy.node.String(), hyEntry.node.String(), hyExit.node.String()})
		_, _ = db.Exec(clean, "DELETE FROM cascades WHERE name LIKE 'gre-activation-%'")
		_, _ = db.Exec(clean, "DELETE FROM nodes WHERE id=ANY($1::uuid[])", []uuid.UUID{left.node, right.node, wrongReady.node, released.node, legacy.node, hyEntry.node, hyExit.node})
		_, _ = db.Exec(clean, "DELETE FROM api_tokens WHERE created_by_admin_id=$1", admin)
		_, _ = db.Exec(clean, "DELETE FROM admin_users WHERE id=$1", admin)
		_, _ = db.Exec(clean, "DELETE FROM keygen_ca WHERE id=1 AND cert_pem=$1", pki.ca.certPEM)
	})

	cache := miniredis.RunT(t)
	listen, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listen.Addr().String()
	_ = listen.Close()
	origin := "http://" + address
	env := map[string]string{
		"ICESLAB_STAND_LISTEN": address, "ICESLAB_STAND_DATABASE_URL": dsn,
		"ICESLAB_STAND_REDIS_URL": "redis://" + cache.Addr(), "ICESLAB_STAND_JWT_SECRET": uuid.NewString(),
		"ICESLAB_STAND_PUBLIC_URL": origin, "ICESLAB_STAND_NODE_ENV": "test", "ICESLAB_STAND_PROFILE_CONNECT_PEERS": "",
	}
	cfg, err := settings.APIStandFromEnv(func(key string) (string, bool) { value, ok := env[key]; return value, ok })
	if err != nil {
		t.Fatal("configure API stand: ", err)
	}
	standCtx, stopStand := context.WithCancel(ctx)
	standDone := make(chan error, 1)
	go func() {
		standDone <- app.RunAPIStand(standCtx, cfg, settings.Notifications{}, "gre-activation-test", logger)
	}()
	t.Cleanup(func() {
		stopStand()
		select {
		case err := <-standDone:
			if err != nil {
				t.Error("stop API stand: ", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("API stand did not stop")
		}
	})
	call := greR2WaitForStand(t, ctx, origin, fullToken)
	var gatedCascadeID uuid.UUID
	var gatedDirectionID uuid.UUID
	transport := fleet.NewUserTransport(fleet.NewNodes(db))
	t.Cleanup(transport.CloseIdleConnections)

	t.Run("two endpoints are independently ready over verified mTLS", func(t *testing.T) {
		for _, agent := range []*greActivationAgent{left, right} {
			health, err := transport.PollHealth(ctx, agent.node)
			if err != nil || !health.GRETunnelV1 {
				t.Fatalf("health for %s: err=%v greTunnelV1=%v", agent.node, err, health.GRETunnelV1)
			}
			generation, err := transport.ReadGREGeneration(ctx, agent.node)
			if err != nil || generation.Generation != agent.generation {
				t.Fatalf("generation for %s: err=%v got=%s want=%s", agent.node, err, generation.Generation, agent.generation)
			}
		}
		if !left.verified.Load() || !right.verified.Load() {
			t.Fatal("mTLS verification was not observed by both agents")
		}
	})

	t.Run("wrong readiness is rejected before intent", func(t *testing.T) {
		wrongReady.ready.Store(false)
		if _, err := transport.ReadGREGeneration(ctx, wrongReady.node); err == nil {
			t.Fatal("unready agent generation was accepted")
		}
		if wrongReady.intents.Load() != 0 || wrongReady.controls.Load() != 0 {
			t.Fatal("readiness probe caused GRE writes")
		}
	})

	t.Run("legacy node with tunnel and apply but no renewal is ineligible", func(t *testing.T) {
		// Verify the agent report independently of the public admission bit.
		health, err := transport.PollHealth(ctx, legacy.node)
		if err != nil || !health.GRETunnelV1 || !health.GREApplyV1 || health.GRERenewalV1 {
			t.Fatal("legacy health must advertise apply without renewal")
		}
		var legacyReport bool
		if err = db.QueryRow(ctx, `SELECT cores @> '{"greApplyV1":true,"greRenewalV1":false}'::jsonb FROM nodes WHERE id=$1`, legacy.node).Scan(&legacyReport); err != nil || !legacyReport {
			t.Fatal("legacy catalog must advertise apply without renewal")
		}
		status, body := call(http.MethodGet, "/api/nodes", fullToken, "")
		if status != http.StatusOK {
			t.Fatalf("GET /api/nodes status=%d body=%s", status, body)
		}
		found, tunnel, apply, renewal := greActivationNodeFlags(body, legacy.node)
		if !found || !tunnel || apply || renewal {
			t.Fatalf("legacy capability flags found=%v tunnel=%v apply=%v renewal=%v", found, tunnel, apply, renewal)
		}
		if greActivationCapabilityReady(tunnel, apply, renewal) {
			t.Fatal("legacy node without greRenewalV1 was considered eligible")
		}
		status, response := call(http.MethodPost, "/api/cascades", fullToken, greActivationCascadeBody("gre-activation-legacy", legacy.node, right.node))
		if status != http.StatusConflict || greR2Error(response) != "LINK_UNDERLAY_NOT_ON_NODE" {
			t.Fatalf("legacy GRE activation status=%d error=%q", status, greR2Error(response))
		}
		greR2AssertNoCascadeEffects(t, ctx, db, "gre-activation-legacy", []uuid.UUID{legacy.node, right.node})
		generation, err := transport.ReadGREGeneration(ctx, legacy.node)
		if err != nil {
			t.Fatal("legacy generation probe: ", err)
		}
		intent := wire.GREAdmittedIntent{GREIdentity: wire.GREIdentity{
			LinkID: uuid.New(), Revision: "legacy", AttemptID: uuid.New(), NodeID: legacy.node,
			PeerNodeID: left.node, Generation: generation.Generation, PeerGeneration: left.generation,
		}, Material: wire.ChainGRETunnel{LinkID: uuid.NewString(), Revision: "legacy", Iface: "gre1", LocalOuter: "198.51.100.1", RemoteOuter: "198.51.100.2", LocalInnerCIDR: "198.18.0.1/30", RemoteInner: "198.18.0.2", MTU: 1400}, ValidUntil: time.Now().Add(20 * time.Second)}
		if err := transport.AdmitGREIntent(ctx, legacy.node, intent, time.Now().Add(5*time.Second)); err == nil {
			t.Fatal("legacy agent accepted GRE intent without greRenewalV1")
		}
		if legacy.intents.Load() != 0 || legacy.controls.Load() != 0 {
			t.Fatal("legacy agent recorded traffic after refusing renewal-gated intent")
		}
	})

	t.Run("released agent refuses traffic intent", func(t *testing.T) {
		generation, err := transport.ReadGREGeneration(ctx, released.node)
		if err != nil {
			t.Fatal("released agent should still expose its boot generation: ", err)
		}
		intent := wire.GREAdmittedIntent{GREIdentity: wire.GREIdentity{
			LinkID: uuid.New(), Revision: "7", AttemptID: uuid.New(), NodeID: released.node,
			PeerNodeID: left.node, Generation: generation.Generation, PeerGeneration: left.generation,
		}, Material: wire.ChainGRETunnel{LinkID: uuid.NewString(), Revision: "7", Iface: "gre1", LocalOuter: "198.51.100.1", RemoteOuter: "198.51.100.2", LocalInnerCIDR: "198.18.0.1/30", RemoteInner: "198.18.0.2", MTU: 1400}, ValidUntil: time.Now().Add(20 * time.Second)}
		if err := transport.AdmitGREIntent(ctx, released.node, intent, time.Now().Add(5*time.Second)); err == nil {
			t.Fatal("released agent admitted a traffic intent")
		}
		if released.controls.Load() != 0 {
			t.Fatal("released agent received a control command after refusing intent")
		}
	})

	t.Run("operator GRE activation follows the production admission gate", func(t *testing.T) {
		status, body := call(http.MethodGet, "/api/nodes", fullToken, "")
		if status != http.StatusOK {
			t.Fatalf("GET /api/nodes status=%d body=%s", status, body)
		}
		for _, node := range []uuid.UUID{left.node, right.node} {
			found, tunnel, apply, renewal := greActivationNodeFlags(body, node)
			if !found || !tunnel || (cascades.GREProductionAdmitted && !greActivationCapabilityReady(tunnel, apply, renewal)) {
				t.Fatalf("node %s capability found=%v tunnel=%v apply=%v renewal=%v", node, found, tunnel, apply, renewal)
			}
		}
		requestBody := greR2CascadeBody("gre-activation-gated", left.node, right.node, "gre")
		if cascades.GREProductionAdmitted {
			requestBody = greActivationCascadeBody("gre-activation-gated", left.node, right.node)
		}
		status, body = call(http.MethodPost, "/api/cascades", fullToken, requestBody)
		if !cascades.GREProductionAdmitted {
			if status != http.StatusConflict || greR2Error(body) != "GRE_MATERIAL_UNAVAILABLE" {
				t.Fatalf("GRE activation gate: status=%d error=%q body=%s", status, greR2Error(body), body)
			}
			greR2AssertNoCascadeEffects(t, ctx, db, "gre-activation-gated", []uuid.UUID{left.node, right.node})
			return
		}
		if status != http.StatusCreated {
			t.Fatalf("GRE positive activation: status=%d error=%q body=%s", status, greR2Error(body), body)
		}
		var created struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(body, &created); err != nil || created.ID == "" {
			t.Fatalf("positive response omitted cascade id: %s", body)
		}
		var parseIDErr error
		gatedCascadeID, parseIDErr = uuid.Parse(created.ID)
		if parseIDErr != nil {
			t.Fatal("positive response cascade id: ", parseIDErr)
		}
		var linkID uuid.UUID
		if err := db.QueryRow(ctx, "SELECT link_id FROM panel.gre_links WHERE cascade_id=$1::uuid", created.ID).Scan(&linkID); err != nil {
			t.Fatal("read durable GRE link id: ", err)
		}
		effects := &greActivationEffects{}
		worker := cascades.NewWriter(db, cascades.WriterDependencies{Effects: effects})
		progress, err := worker.RunGRELinkWithProof(ctx, transport, linkID)
		if err != nil || progress.Phase != wire.GREActivated || !progress.Ready {
			t.Fatalf("real GRE worker/reconcile: err=%v phase=%s ready=%v", err, progress.Phase, progress.Ready)
		}
		if effects.deliveries.Load() != 2 {
			t.Fatalf("worker effects deliveries=%d want 2", effects.deliveries.Load())
		}
		if left.intents.Load() < 1 || right.intents.Load() < 1 || left.controls.Load() < 3 || right.controls.Load() < 3 {
			t.Fatalf("worker did not drive both synthetic agents: intents=%d/%d controls=%d/%d", left.intents.Load(), right.intents.Load(), left.controls.Load(), right.controls.Load())
		}
	})

	t.Run("VLESS hy2 and TUIC require the multi-protocol capability", func(t *testing.T) {
		status, body := call(http.MethodGet, "/api/nodes", fullToken, "")
		if status != http.StatusOK {
			t.Fatalf("GET /api/nodes status=%d body=%s", status, body)
		}
		for _, node := range []uuid.UUID{left.node, right.node} {
			found, tunnel, apply, renewal := greActivationNodeFlags(body, node)
			multi := greActivationMultiProtocolFlag(body, node)
			if !found || !tunnel || !apply || !renewal || !multi {
				t.Fatalf("node %s is not multi-protocol GRE ready: found=%v tunnel=%v apply=%v renewal=%v multi=%v", node, found, tunnel, apply, renewal, multi)
			}
		}
		if err := db.QueryRow(ctx, "SELECT id FROM cascade_directions WHERE cascade_id=$1 ORDER BY tag LIMIT 1", gatedCascadeID).Scan(&gatedDirectionID); err != nil {
			t.Fatal("read durable GRE direction id: ", err)
		}
		for _, protocol := range []string{"vless", "hy2", "tuic"} {
			status, response := call(http.MethodPut, "/api/cascades/"+gatedCascadeID.String(), fullToken, greActivationProtocolUpdateBody(gatedDirectionID, left.node, right.node, protocol))
			if status != http.StatusOK {
				t.Fatalf("%s GRE rotation status=%d error=%q body=%s", protocol, status, greR2Error(response), response)
			}
			var linkID uuid.UUID
			if err := db.QueryRow(ctx, "SELECT link_id FROM panel.gre_links WHERE cascade_id=$1::uuid", gatedCascadeID).Scan(&linkID); err != nil {
				t.Fatal(protocol, " durable GRE link: ", err)
			}
			var rawMaterial []byte
			if queryErr := db.QueryRow(ctx, "SELECT config FROM cascade_links WHERE cascade_id=$1 ORDER BY direction_tag LIMIT 1", gatedCascadeID).Scan(&rawMaterial); queryErr != nil {
				t.Fatal(protocol, " read rotated link protocol: ", queryErr)
			}
			cred := linkmaterial.ParseLinkCred(rawMaterial)
			if cred == nil || cred.Protocol != protocol || cred.Underlay != "gre" || cred.TLS == nil || (protocol == "vless" && cred.Reality != nil) {
				t.Fatalf("%s material is not GRE pinned TLS credential", protocol)
			}
			var progress cascades.GREProgress
			var err error
			activated := false
			for attempt := 0; attempt < 3; attempt++ {
				effects := &greActivationEffects{}
				progress, err = cascades.NewWriter(db, cascades.WriterDependencies{Effects: effects}).RunGRELinkWithProof(ctx, transport, linkID)
				if err != nil {
					t.Fatalf("%s worker/reconcile: %v", protocol, err)
				}
				if progress.Phase == wire.GREActivated && progress.Ready {
					if effects.deliveries.Load() != 2 {
						t.Fatalf("%s activation effects deliveries=%d want 2", protocol, effects.deliveries.Load())
					}
					activated = true
					break
				}
				if progress.Phase != wire.GRERemoved {
					t.Fatalf("%s worker/reconcile phase=%s ready=%v", protocol, progress.Phase, progress.Ready)
				}
			}
			if !activated {
				t.Fatalf("%s worker/reconcile did not return to activated", protocol)
			}
			if !left.verified.Load() || !right.verified.Load() {
				t.Fatalf("%s lost mTLS verification on both synthetic agents", protocol)
			}
		}
	})

	t.Run("mixed multi-protocol versions fail closed before any effect", func(t *testing.T) {
		if _, err := db.Exec(ctx, `UPDATE nodes SET cores=jsonb_set(cores,'{greMultiProtocolV1}','false'::jsonb,true) WHERE id=$1`, right.node); err != nil {
			t.Fatal("downgrade synthetic right node: ", err)
		}
		t.Cleanup(func() {
			_, _ = db.Exec(context.Background(), `UPDATE nodes SET cores=jsonb_set(cores,'{greMultiProtocolV1}','true'::jsonb,true) WHERE id=$1`, right.node)
		})
		beforeJobs := greR2JobCount(t, ctx, db, []uuid.UUID{left.node, right.node})
		status, response := call(http.MethodPut, "/api/cascades/"+gatedCascadeID.String(), fullToken, greActivationProtocolUpdateBody(gatedDirectionID, left.node, right.node, "vless"))
		if status != http.StatusConflict || greR2Error(response) != "GRE_PROTOCOL_NOT_ON_NODE" {
			t.Fatalf("mixed-version VLESS GRE status=%d error=%q body=%s", status, greR2Error(response), response)
		}
		if after := greR2JobCount(t, ctx, db, []uuid.UUID{left.node, right.node}); after != beforeJobs {
			t.Fatalf("mixed-version refusal changed jobs: before=%d after=%d", beforeJobs, after)
		}
	})

	t.Run("hysteria entry uses the bound GRE listener", func(t *testing.T) {
		if !cascades.GREProductionAdmitted {
			t.Fatal("operator GRE admission is required for this test")
		}
		if _, err := db.Exec(ctx, `UPDATE nodes SET cores=jsonb_set(cores, '{cores}', (cores->'cores') ||
			'[{"name":"hysteria","engine":"hysteria","version":"2.6.1","running":true,"installed":true}]'::jsonb)
			WHERE id=$1`, hyEntry.node); err != nil {
			t.Fatal("seed Hysteria capability")
		}
		payload := strings.Replace(greActivationCascadeBody("gre-activation-hysteria", hyEntry.node, hyExit.node),
			`"entryProtocol":"xray"`, `"entryProtocol":"hysteria"`, 1)
		status, body := call(http.MethodPost, "/api/cascades", fullToken, payload)
		if status != http.StatusCreated {
			t.Fatalf("Hysteria GRE activation status=%d error=%q", status, greR2Error(body))
		}
		var created struct{ ID uuid.UUID }
		if json.Unmarshal(body, &created) != nil || created.ID == uuid.Nil {
			t.Fatal("no Hysteria cascade ID")
		}
		var link uuid.UUID
		if err := db.QueryRow(ctx, "SELECT link_id FROM panel.gre_links WHERE cascade_id=$1", created.ID).Scan(&link); err != nil {
			t.Fatal("read Hysteria GRE link")
		}
		effects := &greActivationEffects{}
		worker := cascades.NewWriter(db, cascades.WriterDependencies{Effects: effects})
		progress, err := worker.RunGRELinkWithProof(ctx, transport, link)
		if err != nil || progress.Phase != wire.GREActivated || !progress.Ready || effects.deliveries.Load() != 2 {
			t.Fatal("Hysteria GRE worker did not activate both sides")
		}
		checkHysteriaGRERequest(t, ctx, db, hyEntry.node)
	})

	t.Run("second squad token cannot write cascades", func(t *testing.T) {
		beforeJobs := greR2JobCount(t, ctx, db, []uuid.UUID{left.node, right.node})
		status, body := call(http.MethodPost, "/api/cascades", readToken, greR2CascadeBody("gre-activation-forbidden", left.node, right.node, "gre"))
		if status != http.StatusForbidden || greR2Error(body) != "FORBIDDEN" {
			t.Fatalf("scoped token status=%d error=%q body=%s", status, greR2Error(body), body)
		}
		var cascades int
		if err := db.QueryRow(ctx, "SELECT count(*) FROM cascades WHERE name=$1", "gre-activation-forbidden").Scan(&cascades); err != nil {
			t.Fatal(err)
		}
		afterJobs := greR2JobCount(t, ctx, db, []uuid.UUID{left.node, right.node})
		if cascades != 0 || afterJobs != beforeJobs {
			t.Fatalf("GRE refusal left effects: cascades=%d jobsBefore=%d jobsAfter=%d", cascades, beforeJobs, afterJobs)
		}
	})

	t.Run("operator stand subscription path never exposes internals", func(t *testing.T) {
		status, body := call(http.MethodGet, "/sub/synthetic-gre-token", "", "")
		if status != http.StatusNotFound && status != http.StatusUnauthorized {
			t.Fatalf("unexpected operator subscription status=%d body=%s", status, body)
		}
		for _, marker := range []string{"198.18.0.1", "greTunnelV1", "privateKey", left.server.Listener.Addr().String()} {
			if strings.Contains(string(body), marker) {
				t.Fatalf("operator stand leaked internal marker %q: %s", marker, body)
			}
		}
	})
}

type greActivationAgent struct {
	node       uuid.UUID
	generation uuid.UUID
	server     *httptest.Server
	ready      atomic.Bool
	released   atomic.Bool
	verified   atomic.Bool
	renewal    atomic.Bool
	multi      atomic.Bool
	expires    atomic.Int64
	intents    atomic.Int32
	controls   atomic.Int32
}

type greActivationEffects struct{ deliveries atomic.Int32 }

var greActivationBindCounter atomic.Uint32

func (e *greActivationEffects) EnqueueInboundSync(ctx context.Context, tx pgx.Tx, _ uuid.UUID) error {
	if _, err := tx.Exec(ctx, "SELECT 1"); err != nil {
		return err
	}
	e.deliveries.Add(1)
	return nil
}

func newGREActivationAgent(t *testing.T, pki greR2PKI, ready bool) *greActivationAgent {
	t.Helper()
	a := &greActivationAgent{node: uuid.New(), generation: uuid.New()}
	a.ready.Store(ready)
	a.renewal.Store(true)
	a.multi.Store(true)
	a.server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			http.Error(w, "mTLS required", http.StatusUnauthorized)
			return
		}
		a.verified.Store(true)
		switch r.URL.Path {
		case "/healthz":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "greTunnelV1": true, "greApplyV1": true, "greRenewalV1": a.renewal.Load(), "greMultiProtocolV1": a.multi.Load(), "arch": "amd64", "chainEngine": "singbox", "cores": []map[string]any{{"name": "xray", "engine": "xray", "version": "26.3.27", "running": true, "installed": true}, {"name": "singbox", "engine": "singbox", "version": "1.12.0", "running": true, "installed": true}, {"name": "amneziawg", "engine": "amneziawg", "version": "1.0.0", "running": true, "installed": true}}, "chain": map[string]any{"running": true, "reservedPorts": []any{}}})
		case wire.GREGenerationPath:
			if !a.ready.Load() {
				http.Error(w, "generation unavailable", http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(wire.GREGeneration{NodeID: a.node, Generation: a.generation})
		case "/entryRosterEpoch":
			_ = json.NewEncoder(w).Encode(map[string]any{"owned": false, "epoch": strings.Repeat("a", 64)})
		case wire.GREIntentPath:
			if !a.renewal.Load() {
				http.Error(w, "GRE renewal capability required", http.StatusConflict)
				return
			}
			var intent wire.GREAdmittedIntent
			if json.NewDecoder(r.Body).Decode(&intent) != nil || !a.ready.Load() || a.released.Load() && !intent.RemoveOnly {
				http.Error(w, "GRE intent refused", http.StatusConflict)
				return
			}
			a.intents.Add(1)
			a.expires.Store(intent.ValidUntil.UnixNano())
			w.WriteHeader(http.StatusNoContent)
		case wire.GREProofPath:
			if !a.renewal.Load() {
				http.Error(w, "GRE renewal capability required", http.StatusConflict)
				return
			}
			var proof wire.GREProofBundle
			if json.NewDecoder(r.Body).Decode(&proof) != nil || proof.NodeID != a.node || proof.Generation != a.generation {
				http.Error(w, "GRE proof refused", http.StatusConflict)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case wire.GREControlPath:
			if !a.renewal.Load() {
				http.Error(w, "GRE renewal capability required", http.StatusConflict)
				return
			}
			var command wire.GRECommand
			if json.NewDecoder(r.Body).Decode(&command) != nil || a.released.Load() {
				http.Error(w, "GRE control refused", http.StatusConflict)
				return
			}
			a.controls.Add(1)
			phase := map[wire.GREPhase]wire.GREPhase{wire.GREPrepare: wire.GREPrepared, wire.GREProbe: wire.GREProbed, wire.GREActivate: wire.GREActivated, wire.GRERemove: wire.GRERemoved}[command.Command]
			if phase == "" {
				http.Error(w, "unknown phase", http.StatusBadRequest)
				return
			}
			ack := wire.GREACK{GREIdentity: command.GREIdentity, Phase: phase}
			if command.Command != wire.GRERemove {
				expires := time.Unix(0, a.expires.Load())
				if expires.IsZero() {
					expires = time.Now().Add(20 * time.Second)
				}
				ack.ExpiresAt = &expires
			}
			_ = json.NewEncoder(w).Encode(ack)
		default:
			http.NotFound(w, r)
		}
	}))
	a.server.Config.ErrorLog = log.New(io.Discard, "", 0)
	pair, err := tls.X509KeyPair([]byte(pki.agent.certPEM), []byte(pki.agent.keyPEM))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(pki.ca.cert)
	a.server.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert}
	bindAddress := "127.0.0.1:0"
	if os.Getenv("ICESLAB_GRE_ACTIVATION_LOOPBACK_ONLY") != "1" {
		bindAddress = fmt.Sprintf("192.0.2.%d:0", 10+greActivationBindCounter.Add(1))
	}
	listener, err := net.Listen("tcp4", bindAddress)
	if err != nil {
		t.Fatal("listen synthetic GRE agent on "+bindAddress+": ", err)
	}
	a.server.Listener = listener
	a.server.StartTLS()
	return a
}

func (a *greActivationAgent) Close() { a.server.Close() }

func checkHysteriaGRERequest(t *testing.T, ctx context.Context, db *pgxpool.Pool, node uuid.UUID) {
	t.Helper()
	conn, err := db.Acquire(ctx)
	if err != nil {
		t.Fatal("acquire Hysteria renderer connection")
	}
	defer conn.Release()
	if err = provision.EnsureNodeChainSecret(ctx, conn, node); err != nil {
		t.Fatal("prepare chain secret")
	}
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal("begin Hysteria renderer snapshot")
	}
	defer func() { _ = tx.Rollback(ctx) }()
	req, err := provision.InboundRequest(ctx, tx, node, time.Now().UTC())
	if err != nil {
		t.Fatalf("render Hysteria GRE snapshot: %T", err)
	}
	if req == nil || req.Chain == nil || len(req.Chain.GRETunnels) != 1 ||
		len(req.Chain.Socks) != 1 || req.Chain.Socks[0].Tag <= 0 {
		t.Fatal("expected one bound GRE direction")
	}
	core, listener := req.Chain.UserCore, req.Chain.Socks[0]
	if core == nil || core.Engine != "hysteria" || core.Socks == nil ||
		core.Socks.Port != listener.Port || listener.Port != 26000+listener.Tag {
		t.Fatal("Hysteria handoff misses the GRE listener")
	}
	var cfg struct {
		Inbounds []struct {
			Type   string
			Listen string
			Port   int `json:"listen_port"`
			Users  []struct{ Username, Password string }
		}
		Route struct{ Final string }
	}
	if json.Unmarshal(req.Chain.Config, &cfg) != nil || len(cfg.Inbounds) != 1 || cfg.Route.Final != fmt.Sprintf("out-d%d", listener.Tag) {
		t.Fatal("incorrect GRE route")
	}
	in := cfg.Inbounds[0]
	if in.Type != "socks" || in.Listen != "127.0.0.1" || in.Port != core.Socks.Port || len(in.Users) != 1 ||
		in.Users[0].Username != core.Socks.Username || in.Users[0].Password != core.Socks.Password || core.Socks.Password == "" {
		t.Fatal("Hysteria and the loopback SOCKS listener disagree")
	}
}

func greActivationSeed(t *testing.T, ctx context.Context, db *pgxpool.Pool, pki greR2PKI, agents ...*greActivationAgent) (uuid.UUID, string, string) {
	t.Helper()
	if _, err := db.Exec(ctx, `INSERT INTO keygen_ca(id,cert_pem,private_key_pem,panel_client_cert_pem,panel_client_key_pem) VALUES(1,$1,$2,$3,$4)`, pki.ca.certPEM, pki.ca.keyPEM, pki.panel.certPEM, pki.panel.keyPEM); err != nil {
		t.Fatal("seed mTLS authority: ", err)
	}
	admin := uuid.New()
	if _, err := db.Exec(ctx, "INSERT INTO admin_users(id,username,password_hash,updated_at) VALUES($1,$2,'fixture',now())", admin, "gre-activation-"+admin.String()); err != nil {
		t.Fatal(err)
	}
	for _, agent := range agents {
		renewal := "false"
		if agent.renewal.Load() {
			renewal = "true"
		}
		multi := "false"
		if agent.multi.Load() {
			multi = "true"
		}
		cores := `{"greTunnelV1":true,"greApplyV1":true,"greRenewalV1":` + renewal + `,"greMultiProtocolV1":` + multi + `,"chainEngine":"singbox","cores":[{"name":"xray","engine":"xray","version":"26.3.27","running":true,"installed":true},{"name":"singbox","engine":"singbox","version":"1.12.0","running":true,"installed":true},{"name":"amneziawg","engine":"amneziawg","version":"1.0.0","running":true,"installed":true}],"arch":"amd64"}`
		if _, err := db.Exec(ctx, `INSERT INTO nodes(id,name,address,status,heartbeat_secret,cores,updated_at) VALUES($1,$2,$3,'online',decode(repeat('01',32),'hex'),$4::jsonb,now())`, agent.node, "gre-activation-"+agent.node.String()[:8], agent.server.Listener.Addr().String(), cores); err != nil {
			t.Fatal(err)
		}
	}
	full := "icp_" + uuid.NewString()
	read := "icp_" + uuid.NewString()
	for _, token := range []struct {
		value  string
		name   string
		scopes string
	}{
		{full, "gre-activation-full", `["*"]`},
		{read, "gre-activation-read", `["cascades:read"]`},
	} {
		digest := sha256.Sum256([]byte(token.value))
		if _, err := db.Exec(ctx, `INSERT INTO api_tokens(id,name,token_hash,scopes,operations,created_by_admin_id) VALUES($1,$2,$3,$4::jsonb,NULL,$5)`, uuid.New(), token.name, hex.EncodeToString(digest[:]), token.scopes, admin); err != nil {
			t.Fatal(err)
		}
	}
	return admin, full, read
}

func greActivationDatabaseAllowed(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") && net.ParseIP(u.Hostname()).IsLoopback() && u.Path == "/iceslab_gre_activation_test" && (u.RawQuery == "" || u.RawQuery == "sslmode=disable") && u.Fragment == ""
}

func greActivationNodeFlags(body []byte, id uuid.UUID) (found, tunnel, apply, renewal bool) {
	var value any
	if json.Unmarshal(body, &value) != nil {
		return false, false, false, false
	}
	return greActivationWalkNodeFlags(value, id.String())
}

func greActivationWalkNodeFlags(value any, id string) (bool, bool, bool, bool) {
	switch node := value.(type) {
	case []any:
		for _, item := range node {
			if found, tunnel, apply, renewal := greActivationWalkNodeFlags(item, id); found {
				return found, tunnel, apply, renewal
			}
		}
	case map[string]any:
		if nodeID, ok := node["id"].(string); ok && nodeID == id {
			return true, greActivationFindBool(node, "greTunnelV1"), greActivationFindBool(node, "greApplyV1"), greActivationFindBool(node, "greRenewalV1")
		}
		for _, item := range node {
			if found, tunnel, apply, renewal := greActivationWalkNodeFlags(item, id); found {
				return found, tunnel, apply, renewal
			}
		}
	}
	return false, false, false, false
}

func greActivationFindBool(value map[string]any, key string) bool {
	if result, ok := value[key].(bool); ok {
		return result
	}
	for _, item := range value {
		switch nested := item.(type) {
		case map[string]any:
			if greActivationFindBool(nested, key) {
				return true
			}
		case []any:
			for _, child := range nested {
				if object, ok := child.(map[string]any); ok && greActivationFindBool(object, key) {
					return true
				}
			}
		}
	}
	return false
}

func greActivationMultiProtocolFlag(body []byte, id uuid.UUID) bool {
	var value any
	if json.Unmarshal(body, &value) != nil {
		return false
	}
	return greActivationWalkMultiProtocolFlag(value, id.String())
}

func greActivationWalkMultiProtocolFlag(value any, id string) bool {
	switch node := value.(type) {
	case []any:
		for _, item := range node {
			if greActivationWalkMultiProtocolFlag(item, id) {
				return true
			}
		}
	case map[string]any:
		if nodeID, ok := node["id"].(string); ok && nodeID == id {
			return greActivationFindBool(node, "greMultiProtocolV1")
		}
		for _, item := range node {
			if greActivationWalkMultiProtocolFlag(item, id) {
				return true
			}
		}
	}
	return false
}

func greActivationCapabilityReady(tunnel, apply, renewal bool) bool {
	return tunnel && apply && renewal
}

func greActivationCascadeBody(name string, from, to uuid.UUID) string {
	return fmt.Sprintf(`{"name":%q,"enabled":true,"mode":"chain","positions":[{"position":0,"nodeIds":[%q],"entryProtocol":"xray","linkProtocol":"shadowsocks","linkParams":{"underlay":"gre","greMtu":1400}}],"directions":[{"nodeIds":[%q],"linkProtocol":"shadowsocks","linkParams":{"underlay":"gre","greMtu":1400}}]}`, name, from, to)
}

func greActivationProtocolUpdateBody(directionID, from, to uuid.UUID, protocol string) string {
	return fmt.Sprintf(`{"positions":[{"position":0,"nodeIds":[%q],"entryProtocol":"xray","linkProtocol":%q,"linkParams":{"underlay":"gre","greMtu":1400}}],"directions":[{"id":%q,"nodeIds":[%q],"linkProtocol":%q,"linkParams":{"underlay":"gre","greMtu":1400}}]}`, from, protocol, directionID, to, protocol)
}

func greActivationAssertFresh(t *testing.T, ctx context.Context, db *pgxpool.Pool) {
	t.Helper()
	var fresh bool
	if err := db.QueryRow(ctx, `SELECT current_database()='iceslab_gre_activation_test' AND NOT EXISTS(SELECT FROM keygen_ca) AND NOT EXISTS(SELECT FROM nodes) AND NOT EXISTS(SELECT FROM cascades) AND NOT EXISTS(SELECT FROM admin_users) AND NOT EXISTS(SELECT FROM api_tokens)`).Scan(&fresh); err != nil || !fresh {
		t.Fatal("GRE activation fixture must be a fresh migrated database")
	}
}

func greActivationAssertPreBootstrap(t *testing.T, ctx context.Context, db *pgxpool.Pool) {
	t.Helper()
	var safe bool
	if err := db.QueryRow(ctx, `SELECT current_database() = 'iceslab_gre_activation_test'
		AND inet_server_addr() IS NOT NULL
		AND (inet_server_addr() = '127.0.0.1'::inet OR inet_server_addr() = '::1'::inet)
		AND to_regnamespace('panel') IS NULL
		AND NOT EXISTS (
			SELECT FROM pg_class c
			JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = 'public'
		)`).Scan(&safe); err != nil || !safe {
		t.Fatal("GRE activation database must be a fresh loopback database before bootstrap")
	}
}
