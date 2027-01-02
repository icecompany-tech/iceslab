package devices_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/devices"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

func TestInventoryAndRemovalThroughHTTP(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("PANEL_TEST_DATABASE_URL is not set")
		}
		t.Skip("PANEL_TEST_DATABASE_URL is not set")
	}
	ctx := t.Context()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	id, hidden := uuid.New(), uuid.New()
	group := uuid.New()
	prefix := "inventory-" + id.String()[:8]
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, e := db.Exec(ctx, sql, args...); e != nil {
			t.Fatal(e)
		}
	}
	t.Cleanup(func() {
		_, e := db.Exec(context.Background(), "DELETE FROM users WHERE id=ANY($1::uuid[])", []uuid.UUID{id, hidden})
		if e != nil {
			t.Error(e)
		}
		_, e = db.Exec(context.Background(), "DELETE FROM groups WHERE id=$1", group)
		if e != nil {
			t.Error(e)
		}
	})
	for _, user := range []uuid.UUID{id, hidden} {
		key := user.String()
		exec(`INSERT INTO users (id,short_id,username,subscription_token,hysteria_password,amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at)
              VALUES ($1,$2,$3,$4,'fixture','fixture','fixture','fixture',$5,now())`, user, key[:8], prefix+key[:4], key, uuid.New())
	}
	exec("UPDATE users SET deleted_at=now() WHERE id=$1", hidden)
	exec("INSERT INTO groups(id,name,hwid_device_limit,updated_at) VALUES($1,$2,3,now())", group, prefix)
	exec("INSERT INTO group_members(user_id,group_id) VALUES ($1,$2)", id, group)
	first, second := uuid.New(), uuid.New()
	exec(`INSERT INTO hwid_user_devices(id,user_id,hwid,label,client_family,first_seen_at,last_seen_at)
              VALUES ($1,$2,'phone','Office','Happ','2025-07-02 12:34:56.456789+00','2025-07-03 12:34:56.456789+00'),
                     ($3,$2,'tablet',NULL,NULL,'2025-07-02 12:34:56.456789+00','2025-07-03 12:34:56.456999+00'),
                     ($4,$5,'hidden',NULL,NULL,now(),now())`, first, id, second, uuid.New(), hidden)
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("test", "1"))
	devices.Register(api, api, devices.NewStore(db, 2))
	request := func(method, path string, status int) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		if rec.Code != status {
			t.Fatalf("%s %s: got %d want %d", method, path, rec.Code, status)
		}
		return rec
	}
	type row struct {
		ID                            uuid.UUID
		UserID                        uuid.UUID
		HWID, FirstSeenAt, LastSeenAt string
		Label, Client                 *string
		Used                          int
		Cap                           *int
	}
	type result struct {
		Rows                  []row
		Total, Users, AtLimit int
		Distribution          []struct {
			Bucket string
			Users  int
		}
	}
	page := func(query string) result {
		t.Helper()
		resp := request("GET", "/api/hwid-devices?"+query, 200)
		if resp.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("global inventory was cacheable")
		}
		var p result
		if err := json.Unmarshal(resp.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := page("atLimit=true&limit=1&search=" + prefix)
	if p.Total != 2 || p.Users != 1 || p.AtLimit != 1 || len(p.Rows) != 1 || p.Rows[0].ID != second || p.Rows[0].Used != 2 || p.Rows[0].Cap == nil || *p.Rows[0].Cap != 2 || p.Rows[0].Client != nil || len(p.Distribution) != 5 || p.Distribution[1].Users != 1 {
		t.Fatal("bad full-count summary, nullable fields, ordering or cap")
	}
	p = page("offset=5&search=" + prefix)
	if p.Total != 2 || p.Rows == nil || len(p.Rows) != 0 {
		t.Fatal("empty page lost summary")
	}
	p = page("search=" + prefix + "missing")
	if p.Total != 0 || p.Rows == nil || len(p.Rows) != 0 || len(p.Distribution) != 5 {
		t.Fatal("empty inventory")
	}
	perUser := func(uid uuid.UUID) []map[string]any {
		t.Helper()
		resp := request("GET", "/api/users/"+uid.String()+"/hwid-devices", 200)
		var doc struct{ Devices []map[string]any }
		if err := json.Unmarshal(resp.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		if doc.Devices == nil {
			t.Fatal("devices is null")
		}
		return doc.Devices
	}
	list := perUser(id)
	if len(list) != 2 || len(list[0]) != 6 || list[0]["hwid"] != "tablet" || list[1]["firstSeenAt"] != "2025-07-02T12:34:56.456Z" || list[0]["label"] != nil {
		t.Fatal("per-user projection or ordering changed")
	}
	if len(perUser(hidden)) != 1 || len(perUser(uuid.New())) != 0 {
		t.Fatal("per-user listing must query the matching device rows")
	}
	for _, path := range []string{"/api/hwid-devices?search=a&search=b", "/api/hwid-devices?offset=-1&limit=101&atLimit=no", "/api/users/no/hwid-devices"} {
		request("GET", path, 400)
	}
	request("DELETE", "/api/hwid-devices/no", 400)
	check := func(hwid, want string) {
		t.Helper()
		v, err := users.NewHWIDWriter(db).Authorize(ctx, id, users.TokenSHA256(id.String()), hwid, "Happ", 2)
		if err != nil || v.Status != want {
			t.Fatalf("device enrollment status=%v error=%v", v.Status, err)
		}
	}
	check("new", "denied")
	deleted := request("DELETE", "/api/hwid-devices/"+first.String(), 204)
	if deleted.Body.Len() != 0 {
		t.Fatal("204 with body")
	}
	request("DELETE", "/api/hwid-devices/"+first.String(), 500)
	check("new", "allowed")
	check("phone", "denied")
	if len(perUser(id)) != 2 || len(perUser(hidden)) != 1 {
		t.Fatal("incorrect membership after removing one HWID")
	}
	exec("UPDATE users SET hwid_device_limit=0 WHERE id=$1", id)
	p = page("search=" + prefix)
	if p.AtLimit != 0 || len(p.Rows) != 2 || p.Rows[0].Cap != nil || p.Distribution[1].Users != 1 {
		t.Fatal("explicit unlimited override")
	}
}
