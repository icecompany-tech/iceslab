package app

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/alerts/webhooks"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

// TestSubscriptionKeepsOldAndDropsDeletedHost proves the held snapshot boundary.
// The user and squad grant are synthetic, while hosts are read from the real PG projection.
func TestSubscriptionKeepsOldAndDropsDeletedHost(t *testing.T) {
	runSubscriptionDelete(t, false)
}

func TestSubscriptionDeleteAutoRefresh(t *testing.T) {
	runSubscriptionDelete(t, true)
}

func runSubscriptionDelete(t *testing.T, automatic bool) {
	dsn := os.Getenv("PANEL_SUB_DELETE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a migrated PANEL_SUB_DELETE_TEST_DATABASE_URL")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/iceslab_sub_delete_test" {
		t.Fatal("requires loopback database iceslab_sub_delete_test")
	}
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	n1, n2, p1, p2, b1, b2, h1, h2 := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	addr1 := fmt.Sprintf("127.0.0.1:%d", 10000+int(n1.ID()%1000))
	addr2 := fmt.Sprintf("127.0.0.1:%d", 11000+int(n2.ID()%1000))
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM panel.river_job WHERE args->>'nodeId'=$1 OR args->>'nodeId'=$2`, n1.String(), n2.String())
		_, _ = pool.Exec(context.Background(), `DELETE FROM hosts WHERE id IN ($1,$2)`, h1, h2)
		_, _ = pool.Exec(context.Background(), `DELETE FROM profile_node_bindings WHERE id IN ($1,$2)`, b1, b2)
		_, _ = pool.Exec(context.Background(), `DELETE FROM profiles WHERE id IN ($1,$2)`, p1, p2)
		_, _ = pool.Exec(context.Background(), `DELETE FROM nodes WHERE id IN ($1,$2)`, n1, n2)
	})
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,$2,$3,'online',decode('00','hex'),now()),($4,$5,$6,'online',decode('00','hex'),now())`, []any{n1, "sub-node-a-" + n1.String()[:8], addr1, n2, "sub-node-b-" + n2.String()[:8], addr2}},
		{`INSERT INTO profiles(id,name,protocol,config) VALUES($1,$3,'xray','{"subprotocol":"vless","security":"none"}'),($2,$4,'xray','{"subprotocol":"vless","security":"none"}')`, []any{p1, p2, "sub-profile-a-" + p1.String()[:8], "sub-profile-b-" + p2.String()[:8]}},
		{`INSERT INTO profile_node_bindings(id,node_id,profile_id,port,transport) VALUES($1,$2,$3,443,'tcp'),($4,$5,$6,443,'tcp')`, []any{b1, n1, p1, b2, n2, p2}},
		{`INSERT INTO hosts(id,binding_id,remark,address_override,priority,updated_at,link_changed_at) VALUES($1,$3,'keep','keep.invalid',1,now(),now()),($2,$4,'remove','remove.invalid',2,now(),now())`, []any{h1, h2, b1, b2}},
	} {
		if _, err = pool.Exec(ctx, q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	const token = "snapshot-delete-token"
	user := contract.UserRecord{ID: uuid.NewString(), Username: "snapshot-user", Status: "active", SquadIDs: []string{"all"}, TokenSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(token)))}
	user.Credentials.XrayUUID = h1.String()
	read := func(readCtx context.Context) (snapshot.Snapshot, error) {
		hosts, e := snapshot.ReadDirectHosts(readCtx, pool)
		if e != nil {
			return snapshot.Snapshot{}, e
		}
		filtered := hosts[:0]
		for _, h := range hosts {
			if h.ID == h1.String() || h.ID == h2.String() {
				filtered = append(filtered, h)
			}
		}
		hosts = filtered
		return snapshot.Snapshot{Users: []contract.UserRecord{user}, Squads: []contract.SquadRecord{{ID: "all", HostGrant: &contract.SquadHostGrant{ProfileIDs: []string{p1.String(), p2.String()}, HostIDs: []string{h1.String(), h2.String()}}}}, DirectHosts: hosts, DirectSettings: &snapshot.DirectSettings{Full: &snapshot.FullSettings{ClientFormats: true}, Public: &snapshot.PublicSettings{BrandName: "QA", UpdateIntervalHours: 24}}}, nil
	}
	old, err := read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(old.DirectHosts) != 2 {
		t.Fatalf("direct hosts=%d", len(old.DirectHosts))
	}
	m := mirror.New(kernel.FixedClock(time.Now()))
	var publisher *snapshot.Publisher
	var puller *mirror.Puller
	var oldFingerprint string
	var stopAuto func()
	if automatic {
		publisher = snapshot.NewPublisher(read, kernel.FixedClock(time.Now()))
		if _, err := publisher.Rebuild(ctx); err != nil {
			t.Fatal("initial snapshot rebuild", err)
		}
		server := httptest.NewServer(snapshot.Handler(publisher, 50*time.Millisecond))
		t.Cleanup(server.Close)
		puller = mirror.NewPuller(server.Client(), server.URL, m, slog.Default())
		if err := puller.Once(ctx); err != nil {
			t.Fatal("initial snapshot pull", err)
		}
		oldFingerprint = m.Fingerprint()
		runCtx, cancel := context.WithCancel(ctx)
		publisherDone := make(chan struct{})
		pullerDone := make(chan struct{})
		go func() {
			defer close(publisherDone)
			publisher.Run(runCtx, 20*time.Millisecond, func(err error) { t.Logf("snapshot rebuild: %v", err) })
		}()
		go func() {
			defer close(pullerDone)
			puller.Run(runCtx)
		}()
		stopAuto = func() {
			cancel()
			<-publisherDone
			<-pullerDone
			server.Client().CloseIdleConnections()
		}
	} else {
		if err := m.Apply("old", old, nil); err != nil {
			t.Fatal(err)
		}
	}
	if stopAuto != nil {
		t.Cleanup(stopAuto)
	}
	q, err := webhooks.NewQueue(pool, settings.Notifications{WebhookURLs: []string{"http://127.0.0.1:9/sub-delete"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	api := humago.New(mux, apiConfig("sub-delete"))
	registerDeleteNode(authenticatedRoutes(api, nodeDeleteFixtureVerifier{}, httpjson.ParseBody), pool, q)
	h := subscriptionHTTP{devices: newDevicePatterns(), held: m, queue: &publicRequestLog{}, clock: kernel.FixedClock(time.Now()), check: func(context.Context, devicePayload) (contract.HWIDCheck, error) {
		return contract.HWIDCheck{Status: "allowed", Active: 1}, nil
	}}
	get := func() (int, string) {
		r := httptest.NewRequest("GET", "/sub/"+token+"/raw", nil)
		r.Header.Set("X-Hwid", "known")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if got := w.Header().Get("Vary"); !strings.Contains(got, "Origin") {
			t.Fatalf("vary=%q", got)
		}
		if got := w.Header().Get("Content-Type"); got != "text/plain; charset=utf-8" {
			t.Fatalf("content-type=%q", got)
		}
		return w.Code, w.Body.String()
	}
	oldCode, oldBody := get()
	if oldCode != http.StatusOK {
		t.Fatalf("old status=%d", oldCode)
	}
	if !strings.Contains(oldBody, "keep.invalid") || !strings.Contains(oldBody, "remove.invalid") {
		t.Fatal("old snapshot lost host")
	}
	req := httptest.NewRequest(http.MethodDelete, "/api/nodes/"+n2.String(), nil)
	req.Header.Set("Authorization", "Bearer admin")
	resp := httptest.NewRecorder()
	mux.ServeHTTP(resp, req)
	if resp.Code != http.StatusNoContent {
		t.Fatalf("delete status=%d", resp.Code)
	}
	var freshCode int
	var freshBody string
	if automatic {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			freshCode, freshBody = get()
			if m.Fingerprint() != oldFingerprint && freshCode == http.StatusOK && strings.Contains(freshBody, "keep.invalid") && !strings.Contains(freshBody, "remove.invalid") {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	} else {
		fresh, err := read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.Apply("fresh", fresh, nil); err != nil {
			t.Fatal(err)
		}
		freshCode, freshBody = get()
	}
	if freshCode != http.StatusOK {
		t.Fatalf("fresh status=%d", freshCode)
	}
	if !strings.Contains(freshBody, "keep.invalid") || strings.Contains(freshBody, "remove.invalid") {
		t.Fatal("fresh snapshot did not remove host")
	}
}
