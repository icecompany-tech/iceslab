package parity_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/bindings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	sub "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

func TestHostReorderFastifyParity(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires migrated test PostgreSQL")
	}
	ctx := t.Context()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	ident := pgx.Identifier{"host_order_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
	if _, err = admin.Exec(ctx, "CREATE SCHEMA "+ident); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, e := admin.Exec(context.Background(), "DROP SCHEMA "+ident+" CASCADE"); e != nil {
			t.Error(e)
		}
	}()
	cfg = cfg.Copy()
	cfg.ConnConfig.RuntimeParams["search_path"] = ident + ",public"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := pool.Exec(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	for _, name := range []string{"nodes", "profiles", "hosts", "profile_node_bindings"} {
		exec("CREATE TABLE " + name + " (LIKE public." + name + " INCLUDING ALL)")
	}
	n, p, b, a, z, c := uuid.New(), uuid.New(), uuid.New(), uuid.MustParse("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"), uuid.New(), uuid.New()
	exec("INSERT INTO nodes(id,name,address,status,heartbeat_secret,updated_at) VALUES($1,'local','127.0.0.1','online','fixture',now())", n)
	exec(`INSERT INTO profiles(id,name,protocol,config) VALUES($1,'local','xray','{"subprotocol":"vless","security":"none"}')`, p)
	exec("INSERT INTO profile_node_bindings(id,node_id,profile_id,port,transport) VALUES($1,$2,$3,443,'tcp')", b, n, p)
	exec("INSERT INTO hosts(id,binding_id,remark,address_override,priority,updated_at,link_changed_at) VALUES($1,$4,'First','a.invalid',12,'2000-01-01','2000-01-01'),($2,$4,'Next','b.invalid',13,'2000-01-01','2000-01-01'),($3,$4,'Other','c.invalid',14,'2000-01-01','2000-01-01')", a, z, c, b)
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("host-order", "1"))
	api.UseMiddleware(httpjson.ParseBody)
	bindings.RegisterHostReorder(api, bindings.NewHostOrder(pool))
	put := func(ids any) (int, map[string]any) {
		data, _ := json.Marshal(map[string]any{"hostIds": ids, "ignored": true})
		req := httptest.NewRequest("PUT", "/api/hosts/reorder", bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		var body map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		return w.Code, body
	}
	state := func(id uuid.UUID) (int, time.Time, time.Time) {
		t.Helper()
		var pr int
		var changed, link time.Time
		if e := pool.QueryRow(ctx, "SELECT priority,updated_at,link_changed_at FROM hosts WHERE id=$1", id).Scan(&pr, &changed, &link); e != nil {
			t.Fatal(e)
		}
		return pr, changed, link
	}
	raw := func() []string {
		t.Helper()
		hosts, e := snapshot.ReadDirectHosts(ctx, pool)
		if e != nil {
			t.Fatal(e)
		}
		const token = "fixture-order"
		u := sub.UserRecord{ID: "u", Username: "fixture", Status: "active", SquadIDs: []string{"g"}, TokenSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(token)))}
		u.Credentials.XrayUUID = a.String()
		m := mirror.New(kernel.FixedClock(time.Now()))
		m.Apply("fixture", snapshot.Snapshot{Users: []sub.UserRecord{u}, Squads: []sub.SquadRecord{{ID: "g", HostGrant: &sub.SquadHostGrant{ProfileIDs: []string{p.String()}, HostIDs: []string{a.String(), z.String()}}}}, DirectHosts: hosts, DirectSettings: &snapshot.DirectSettings{}}, nil)
		s, e := m.DirectBody(token, "raw")
		if e != nil {
			t.Fatal(e)
		}
		return strings.Split(s, "\n")
	}
	before := raw()
	if len(before) != 2 || !strings.Contains(before[0], "a.invalid") || !strings.Contains(before[1], "b.invalid") {
		t.Fatal("initial subscriber scope/order")
	}
	za := []string{z.String(), a.String()}
	az := []string{a.String(), z.String()}
	code, body := put(za)
	if code != 200 {
		t.Fatalf("write %d %v", code, body)
	}
	list := body["hosts"].([]any)
	if len(list) != 2 {
		t.Fatal("returned untouched host")
	}
	for i, v := range list {
		h := v.(map[string]any)
		if len(h) != 19 || h["id"] != za[i] || h["priority"] != float64(i) || h["bindingId"] != b.String() || h["portOverride"] != nil || h["updatedAt"] == "2000-01-01T00:00:00.000Z" {
			t.Fatal("write DTO mismatch")
		}
	}
	after := raw()
	if !slices.Equal(after, []string{before[1], before[0]}) {
		t.Fatal("subscription order or contents mismatch")
	}
	_, stamp, link := state(a)
	if pr, updated, unchanged := state(c); pr != 14 || !updated.Equal(unchanged) || !link.Equal(unchanged) {
		t.Fatal("changed untouched host or link timestamp")
	}
	missing := "Bbbbbbbb-bbbb-4BBB-8bbb-bbbbbbbbbbbb"
	mixed := "Aaaaaaaa-aaaa-4AAA-8aaa-aaaaaaaaaaaa"
	for _, x := range []struct {
		ids  any
		code int
		msg  string
	}{{[]string{a.String(), a.String()}, 404, "Host ? not found"}, {[]string{mixed, a.String()}, 404, "Host ? not found"}, {[]string{mixed, missing, uuid.NewString()}, 404, "Host " + missing + " not found"}, {[]string{}, 400, "Invalid input"}, {make([]string, 65), 400, "Invalid input"}, {[]any{false, "bad"}, 400, "Invalid input"}} {
		code, body = put(x.ids)
		if code != x.code || body["message"] != x.msg {
			t.Fatalf("refusal %d %v", code, body)
		}
	}
	if pr, when, _ := state(a); pr != 1 || !stamp.Equal(when) {
		t.Fatal("refusal changed row")
	}
	if code, body = put([]string{strings.ToUpper(a.String()), z.String()}); code != 200 {
		t.Fatalf("uppercase UUID response %d %v", code, body)
	}
	resultRows := body["hosts"].([]any)
	if len(resultRows) != 2 || resultRows[0].(map[string]any)["id"] != a.String() || resultRows[1].(map[string]any)["id"] != z.String() {
		t.Fatal("response lost canonical UUID or request order")
	}
	if pr, _, _ := state(a); pr != 0 {
		t.Fatal("mixed-case write was not committed")
	}
	if code, _ = put(za); code != 200 {
		t.Fatal("repeat")
	}
	exec("ALTER TABLE hosts ADD CHECK(id <> '" + z.String() + "' OR priority<>1)")
	if code, _ = put(az); code != 500 {
		t.Fatal("expected database refusal")
	}
	if pr, _, _ := state(a); pr != 1 {
		t.Fatal("partial update committed")
	}
	exec("ALTER TABLE hosts DROP CONSTRAINT hosts_check")
	type result struct {
		code    int
		correct bool
	}
	done := make(chan result, 2)
	start := make(chan struct{})
	for _, order := range [][]string{az, za} {
		go func(ids []string) {
			<-start
			code, out := put(ids)
			rows, _ := out["hosts"].([]any)
			correct := len(rows) == 2
			for i, row := range rows {
				h := row.(map[string]any)
				correct = correct && h["id"] == ids[i] && h["priority"] == float64(i)
			}
			done <- result{code, correct}
		}(order)
	}
	close(start)
	for range 2 {
		if r := <-done; r.code != 200 || !r.correct {
			t.Fatal("overlapping order requests")
		}
	}
	ap, _, _ := state(a)
	zp, _, _ := state(z)
	if ap+zp != 1 || ap == zp {
		t.Fatal("torn final order")
	}
}
