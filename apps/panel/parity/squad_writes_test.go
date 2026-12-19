package parity_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	sub "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/squads"
)

func squadFixtureLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// This fixture exercises the write handler and the actual queue in a disposable,
// already migrated database. Reorder is global and is only tested on an empty stand.
func TestSquadWriteLifecycle(t *testing.T) {
	dsn := os.Getenv("SQUAD_EDITS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set SQUAD_EDITS_TEST_DATABASE_URL to an empty migrated stand")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil || !squadFixtureLoopback(cfg.ConnConfig.Host) {
		t.Fatal("expected local squad fixture database")
	}
	for _, fb := range cfg.ConnConfig.Fallbacks {
		if !squadFixtureLoopback(fb.Host) {
			t.Fatal("expected local fallback")
		}
	}
	ctx := t.Context()
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	all := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	var empty bool
	if err := db.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM groups WHERE id<>$1) AND NOT EXISTS(SELECT 1 FROM users)
        AND NOT EXISTS(SELECT 1 FROM nodes) AND NOT EXISTS(SELECT 1 FROM panel.river_job)`, all).Scan(&empty); err != nil || !empty {
		t.Fatal("squad fixture needs an empty migrated stand")
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	var hadAll bool
	if err := db.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM groups WHERE id=$1)", all).Scan(&hadAll); err != nil {
		t.Fatal(err)
	}
	if !hadAll {
		exec("INSERT INTO groups (id,name,updated_at) VALUES ($1,'All',now())", all)
	}
	subject, other, disabled, node, profile, binding, host, cascade, direction := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	fixtureIDs := []uuid.UUID{subject, other, disabled}
	groupName := "squad-fixture-" + uuid.NewString()
	queue, err := membership.NewQueue(db, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("fixture", "1"))
	api.UseMiddleware(httpjson.ParseBody)
	squads.RegisterWrites(api, squads.NewWriter(db, queue))
	call := func(method, path string, body any) (int, []byte) {
		var data []byte
		if body != nil {
			data, _ = json.Marshal(body)
		}
		req := httptest.NewRequest(method, "/api/squads"+path, bytes.NewReader(data)).WithContext(ctx)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w.Code, w.Body.Bytes()
	}
	must := func(want int, method, path string, body any) []byte {
		t.Helper()
		code, data := call(method, path, body)
		if code != want {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, code, want, data)
		}
		return data
	}
	t.Cleanup(func() {
		clean, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, s := range []struct {
			q   string
			arg any
		}{
			{"DELETE FROM panel.river_job WHERE args->>'userId'=ANY($1::text[])", []string{subject.String(), other.String(), disabled.String()}},
			{"DELETE FROM users WHERE id=ANY($1::uuid[])", fixtureIDs}, {"DELETE FROM groups WHERE name=$1", groupName}, {"DELETE FROM cascades WHERE id=$1", cascade},
			{"DELETE FROM hosts WHERE id=$1", host}, {"DELETE FROM profile_node_bindings WHERE id=$1", binding}, {"DELETE FROM profiles WHERE id=$1", profile}, {"DELETE FROM nodes WHERE id=$1", node},
		} {
			if _, err := db.Exec(clean, s.q, s.arg); err != nil {
				t.Error("clean squad fixture", err)
			}
		}
		if !hadAll {
			if _, err := db.Exec(clean, "DELETE FROM groups WHERE id=$1", all); err != nil {
				t.Error(err)
			}
		}
	})
	exec("INSERT INTO nodes(id,address,name,status,heartbeat_secret,updated_at,last_inbound_sync_at) VALUES ($1,'127.0.0.1','fixture','online','fixture',now(),now())", node)
	exec("INSERT INTO profiles(id,name,protocol,config) VALUES ($1,$2,'xray','{}')", profile, groupName)
	exec("INSERT INTO profile_node_bindings(id,profile_id,node_id,port,transport) VALUES ($1,$2,$3,443,'tcp')", binding, profile, node)
	exec("INSERT INTO hosts(id,binding_id,updated_at) VALUES ($1,$2,now())", host, binding)
	exec("INSERT INTO cascades(id,name,updated_at) VALUES ($1,$2,now())", cascade, groupName)
	exec("INSERT INTO cascade_directions(id,cascade_id,tag) VALUES ($1,$2,1)", direction, cascade)
	exec("INSERT INTO cascade_direction_nodes(direction_id,node_id) VALUES ($1,$2)", direction, node)
	for _, id := range fixtureIDs {
		status := "active"
		if id == disabled {
			status = "disabled"
		}
		exec(`INSERT INTO users(id,short_id,username,status,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at)
           VALUES($1,$2,$3,$4,$5,'fixture','fixture','fixture','fixture',$6,now())`, id, id.String()[:8], id.String(), status, uuid.NewString(), uuid.New())
	}
	type fields = map[string]any
	body := fields{"name": groupName, "profileIds": []uuid.UUID{profile}, "exitAcl": []fields{{"cascadeId": cascade, "exitNodeIds": []uuid.UUID{node}}}}
	decode := func(data []byte) squads.Squad {
		t.Helper()
		var row squads.Squad
		if err := json.Unmarshal(data, &row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	created := decode(must(201, "POST", "", body))
	if len(created.ExitACL) != 1 || !slices.Equal(created.ExitACL[0].DirectionIDs, []uuid.UUID{direction}) {
		t.Fatal("legacy exit did not select the direction")
	}
	route := "/" + created.ID.String()
	must(409, "POST", "", body)
	must(403, "PUT", "/"+all.String(), fields{})
	must(403, "DELETE", "/"+all.String(), nil)
	must(400, "PUT", route, fields{"routingPreset": "proxy-all", "customRoutingPresetId": uuid.New()})
	must(400, "PUT", route, fields{"customRoutingPresetId": uuid.New()})
	must(400, "PUT", route, fields{"exitAcl": []fields{{"cascadeId": cascade, "directionIds": []uuid.UUID{uuid.New()}}}})
	exec("INSERT INTO group_members(group_id,user_id) VALUES ($1,$2),($1,$3)", created.ID, subject, disabled)
	scope := func(want sub.MembershipAction) {
		t.Helper()
		if err := pgx.BeginTxFunc(ctx, db, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			target, err := sub.DesiredNodeMembership(ctx, tx, subject, node, time.Now())
			if err != nil {
				return err
			}
			if target == nil || target.Action != want {
				t.Errorf("desired membership is %v, expected %s", target, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	scope(sub.MembershipAdd)
	// Keep a writer ahead of the ACL edit. A second member arrives before
	// the editor takes its squad row lock, forcing a fresh member scan.
	held, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback(context.Background()) }()
	if err := sub.LockMembership(ctx, held, subject); err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() {
		code, _ := call("PUT", route, fields{"profileIds": []uuid.UUID{}, "description": "edited"})
		done <- code
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var waiting bool
		if err := db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_locks WHERE locktype='advisory' AND NOT granted AND database=(SELECT oid FROM pg_database WHERE datname=current_database()))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("ACL editor did not wait for membership writer")
		}
		time.Sleep(10 * time.Millisecond)
	}
	exec("INSERT INTO group_members(group_id,user_id) VALUES ($1,$2)", created.ID, other)
	if err := held.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case status := <-done:
		if status != 200 {
			t.Fatalf("edit returned %d", status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("edit did not finish")
	}
	scope(sub.MembershipRemove)
	jobs := func(want int) {
		t.Helper()
		var total, one, two int
		if err := db.QueryRow(ctx, `SELECT count(*), count(*) FILTER(WHERE args=jsonb_build_object('userId',$1::uuid)),count(*) FILTER(WHERE args=jsonb_build_object('userId',$2::uuid)) FROM panel.river_job WHERE kind='membership_reconcile'`, subject, other).Scan(&total, &one, &two); err != nil || total != 2*want || one != want || two != want {
			t.Fatalf("root jobs %d/%d/%d want %d each: %v", total, one, two, want, err)
		}
	}
	jobs(1)
	must(409, "PUT", route, fields{"profileIds": []uuid.UUID{uuid.New()}, "description": "refused"})
	var description string
	if err := db.QueryRow(ctx, "SELECT description FROM groups WHERE id=$1", created.ID).Scan(&description); err != nil || description != "edited" {
		t.Fatal("failed FK left a partial edit")
	}
	jobs(1)
	// A rejected enqueue must roll back both the restored profile and its metadata.
	failing := http.NewServeMux()
	noQueue := humago.New(failing, huma.DefaultConfig("fixture", "1"))
	noQueue.UseMiddleware(httpjson.ParseBody)
	squads.RegisterWrites(noQueue, squads.NewWriter(db, nil))
	q := httptest.NewRequest("PUT", "/api/squads"+route, strings.NewReader(`{"profileIds":["`+profile.String()+`"]}`))
	q.Header.Set("Content-Type", "application/json")
	refusal := httptest.NewRecorder()
	failing.ServeHTTP(refusal, q)
	if refusal.Code != 500 {
		t.Fatal("edit with no queue did not fail")
	}
	jobs(1)
	scope(sub.MembershipRemove)
	must(200, "PUT", route, fields{"profileIds": []uuid.UUID{profile}})
	scope(sub.MembershipAdd)
	jobs(2)
	original := []uuid.UUID{all, created.ID}
	reversed := []uuid.UUID{created.ID, all}
	order := fields{"expectedIds": original, "ids": reversed}
	must(200, "PUT", "/reorder", order)
	must(200, "PUT", "/reorder", order)
	must(409, "PUT", "/reorder", fields{"expectedIds": []uuid.UUID{}, "ids": []uuid.UUID{}})
	jobs(2)
	// Retain a pre-existing second membership for one member while repairing orphans.
	exec("INSERT INTO group_members(group_id,user_id) VALUES ($1,$2)", all, other)
	must(204, "DELETE", route, nil)
	scope(sub.MembershipRemove)
	jobs(3)
	must(404, "DELETE", route, nil)
	var remaining int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM group_members WHERE group_id=$1 AND user_id=ANY($2::uuid[])", all, fixtureIDs).Scan(&remaining); err != nil || remaining != 3 {
		t.Fatal("orphan handling lost a membership")
	}
}
