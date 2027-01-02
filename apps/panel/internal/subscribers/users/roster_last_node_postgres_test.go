package users

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	metering "github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract"
)

func TestRosterDistinguishesNeverFromDeletedLastNode(t *testing.T) {
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a migrated PANEL_TEST_DATABASE_URL")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("cannot connect to the test database")
	}
	defer conn.Close(context.Background())
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("SET LOCAL search_path TO pg_temp")
	for _, table := range []string{"users", "user_traffic", "group_members", "nodes"} {
		exec("CREATE TEMP TABLE " + table + " AS TABLE public." + table + " WITH NO DATA")
	}
	exec("ALTER TABLE nodes ADD PRIMARY KEY (id)")
	exec("ALTER TABLE user_traffic ADD FOREIGN KEY (last_connected_node_id) REFERENCES nodes(id) ON DELETE SET NULL")
	soft, hard, live := uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO nodes(id,name,deleted_at) VALUES ($1,'soft-node',$4),($2,'hard-node',NULL),($3,'live-node',NULL)`, soft, hard, live, now)
	for _, fixture := range []struct {
		name    string
		node    *uuid.UUID
		online  *time.Time
		traffic bool
		deleted *time.Time
	}{
		{name: "seen-soft", node: &soft, online: new(now.Add(-time.Minute)), traffic: true},
		{name: "seen-hard", node: &hard, online: new(now.Add(-2 * time.Minute)), traffic: true},
		{name: "seen-live", node: &live, online: new(now.Add(-3 * time.Minute)), traffic: true},
		{name: "never-missing"},
		{name: "never-null", traffic: true},
		{name: "node-no-time", node: &live, traffic: true},
		{name: "deleted-never", deleted: &now},
	} {
		id := uuid.New()
		exec(`INSERT INTO users(id,short_id,username,status,traffic_limit_strategy,subscription_token,enabled_protocols,created_at,updated_at,deleted_at)
			VALUES($1,$2,$2,'active','no_reset','fixture','[]',$3,$3,$4)`, id, fixture.name, now, fixture.deleted)
		if fixture.traffic {
			exec(`INSERT INTO user_traffic(user_id,online_at,last_connected_node_id,used_traffic_bytes,lifetime_traffic_bytes)
				VALUES($1,$2,$3,0,0)`, id, fixture.online, fixture.node)
		}
	}
	exec("DELETE FROM nodes WHERE id=$1", hard)

	nodes := fleet.NewNodes(tx)
	if names, err := nodes.Names(ctx, []uuid.UUID{soft}); err != nil || names[soft] != "soft-node" {
		t.Fatalf("shared node lookup lost the historical name: %v", err)
	}
	source := &fake{}
	reader := New(NewDBStore(tx), NodeNamesFunc(nodes.UndeletedNames), source, metering.NewTraffic(tx), source, kernel.FixedClock(now))
	mux := http.NewServeMux()
	Register(humago.New(mux, huma.DefaultConfig("test", "1")), reader)
	get := func(query string) Page {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/users?"+query, nil))
		var page Page
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("GET users %s: status=%d err=%v", query, rec.Code, err)
		}
		return page
	}
	namesOf := func(page Page) []string {
		names := make([]string, 0, len(page.Users))
		for _, user := range page.Users {
			names = append(names, user.Username)
		}
		return names
	}
	for _, filter := range []struct {
		query string
		want  []string
	}{
		{query: "nodeId=none", want: []string{"never-missing", "never-null"}},
		{query: "online=never", want: []string{"never-missing", "never-null", "node-no-time"}},
		{query: "nodeId=none&online=never", want: []string{"never-missing", "never-null"}},
	} {
		page := get(filter.query + "&sort=username&limit=10")
		if page.Total != len(filter.want) || !reflect.DeepEqual(namesOf(page), filter.want) {
			t.Errorf("%s: total=%d names=%v, want %v", filter.query, page.Total, namesOf(page), filter.want)
		}
	}
	if page := get("nodeId=none&sort=username&limit=1&page=2"); page.Total != 2 || !reflect.DeepEqual(namesOf(page), []string{"never-null"}) {
		t.Errorf("never page and count differ: total=%d names=%v", page.Total, namesOf(page))
	}
	if page := get("online=never&sort=username&limit=1&page=3"); page.Total != 3 || !reflect.DeepEqual(namesOf(page), []string{"node-no-time"}) {
		t.Errorf("never third page: total=%d names=%v", page.Total, namesOf(page))
	}
	partial := get("nodeId=" + live.String() + "&online=never")
	if partial.Total != 1 || !reflect.DeepEqual(namesOf(partial), []string{"node-no-time"}) {
		t.Fatalf("known node without an observation time: total=%d names=%v", partial.Total, namesOf(partial))
	}
	if user := partial.Users[0]; user.LastOnlineAt != nil || user.LastConnectedNodeID == nil || *user.LastConnectedNodeID != live {
		t.Error("known node filter should preserve the node ID and the missing observation time")
	}
	page := get("sort=lastOnline&order=desc&limit=10")
	if page.Total != 6 || len(page.Users) != 6 || !reflect.DeepEqual(namesOf(page)[:3], []string{"seen-soft", "seen-hard", "seen-live"}) {
		t.Fatalf("lastOnline desc: total=%d names=%v", page.Total, namesOf(page))
	}
	if page.Users[0].LastConnectedNodeID == nil || *page.Users[0].LastConnectedNodeID != soft || page.Users[0].LastConnectedNodeName != nil {
		t.Error("soft-deleted node should retain its ID and omit its name")
	}
	if page.Users[1].LastConnectedNodeID != nil || page.Users[1].LastOnlineAt == nil {
		t.Error("hard-deleted node should clear its ID and retain activity")
	}
	if name := page.Users[2].LastConnectedNodeName; name == nil || *name != "live-node" {
		t.Error("live node lost its display name")
	}
}
