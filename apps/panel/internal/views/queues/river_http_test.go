package queues

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/jackc/pgx/v5/pgxpool"
)

// This test owns a disposable database cloned from the migrated CI template.
func TestRiverQueueHTTP(t *testing.T) {
	dsn := os.Getenv("ICESLAB_QUEUE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires fresh migrated iceslab_queue_test")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/iceslab_queue_test" || u.RawQuery != "" || u.Fragment != "" {
		t.Fatal("expected dedicated loopback database")
	}
	ctx := t.Context()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal("open queue fixture")
	}
	defer db.Close()
	check := func(query string) {
		t.Helper()
		var ok bool
		if err := db.QueryRow(ctx, query).Scan(&ok); err != nil || !ok {
			t.Fatalf("failed check %s: %v", query, err)
		}
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	check("SELECT current_database()='iceslab_queue_test' AND NOT EXISTS (SELECT FROM panel.river_job)")
	exec(`INSERT INTO panel.river_job(kind,queue,args,state,max_attempts,finalized_at,scheduled_at)
SELECT 'add_user','memberships','{}','discarded',3,now(),now()-n*interval '1 second' FROM generate_series(1,52) n;
CREATE SEQUENCE public.queue_probe;
CREATE FUNCTION public.fail_second_queue_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF nextval('public.queue_probe')=2 THEN RAISE EXCEPTION 'second change refused'; END IF;
 IF TG_OP='DELETE' THEN RETURN OLD; END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER queue_probe BEFORE DELETE OR UPDATE ON panel.river_job FOR EACH ROW EXECUTE FUNCTION public.fail_second_queue_change()`)
	mux := http.NewServeMux()
	cfg := huma.DefaultConfig("queues", "test")
	cfg.CreateHooks = nil
	group := huma.NewGroup(humago.New(mux, cfg))
	group.UseMiddleware(httpjson.ParseBody)
	Register(group, NewStore(db))
	call := func(method, path, body string, status int) []byte {
		t.Helper()
		r := httptest.NewRequest(method, "/api/queues/node-users/"+path, strings.NewReader(body))
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s: status %d: %s", path, w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	var page struct {
		Rows  []Job
		Queue Summary
	}
	if err := json.Unmarshal(call("GET", "jobs?state=failed&offset=50", "", 200), &page); err != nil || page.Queue.Failed != 52 || len(page.Rows) != 2 {
		t.Fatalf("second page: %+v %v", page, err)
	}
	a, b := page.Rows[0], page.Rows[1]
	both := fmt.Sprintf(`{"offset":50,"refs":["%s","%s"]}`, a.Ref, b.Ref)
	for _, action := range []string{"clear", "retry"} {
		exec("ALTER SEQUENCE public.queue_probe RESTART WITH 1")
		response := string(call("POST", action, both, 409))
		if !strings.Contains(response, "QUEUE_CHANGED") || strings.Contains(response, "second change refused") || strings.Contains(response, "SQLSTATE") {
			t.Fatalf("unexpected conflict response: %s", response)
		}
		check("SELECT last_value=2 FROM public.queue_probe")
		check("SELECT count(*)=52 AND bool_and(state='discarded') FROM panel.river_job")
	}
	exec("DROP TRIGGER queue_probe ON panel.river_job")
	one := fmt.Sprintf(`{"offset":50,"refs":["%s"]}`, a.Ref)
	call("POST", "retry", one, 200)
	check(fmt.Sprintf("SELECT count(*)=52 AND count(*) FILTER(WHERE state='available' AND id=%s)=1 AND count(*) FILTER(WHERE state='discarded')=51 FROM panel.river_job", a.ID))
	call("POST", "clear", both, 409)
	call("POST", "clear", fmt.Sprintf(`{"offset":50,"refs":["%s"]}`, b.Ref), 200)
	check(fmt.Sprintf("SELECT count(*)=51 AND bool_and(id<>%s) AND count(*) FILTER(WHERE state='available' AND id=%s)=1 FROM panel.river_job", b.ID, a.ID))
}
