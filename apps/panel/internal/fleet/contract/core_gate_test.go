package contract

import (
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func coreGateConn(t *testing.T) *pgx.Conn {
	t.Helper()
	dsn := os.Getenv("PANEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires a migrated PANEL_TEST_DATABASE_URL")
	}
	c, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal("test database unavailable")
	}
	t.Cleanup(func() { _ = c.Close(t.Context()) })
	return c
}
func TestHostCreationCoreFacts(t *testing.T) {
	ctx := t.Context()
	conn := coreGateConn(t)
	tx, e := conn.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback(ctx)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TEMP TABLE nodes ON COMMIT DROP AS SELECT id,name,status,protocol,singbox_engine,intended_engines,cores,core_versions,chain_status,deleted_at FROM public.nodes WITH NO DATA;
 CREATE TEMP TABLE core_release_sources ON COMMIT DROP AS SELECT engine,recommended FROM public.core_release_sources WITH NO DATA;
 CREATE TEMP TABLE xray_catalog_policies ON COMMIT DROP AS SELECT catalog_id,recommended FROM public.xray_catalog_policies WITH NO DATA`)
	id := uuid.New()
	exec(`INSERT INTO nodes(id,name,status,protocol,singbox_engine,intended_engines,core_versions) VALUES($1,'test-node','disabled','tuic',false,'{}','{}')`, id)
	name, err := NodeName(ctx, tx, id)
	if err != nil || name != "test-node" {
		t.Fatalf("node %q: %v", name, err)
	}
	unknown := uuid.New()
	if _, err := NodeName(ctx, tx, unknown); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	report := func(raw string) { t.Helper(); exec("UPDATE nodes SET cores=$1::jsonb WHERE id=$2", raw, id) }
	need := func(err error, code string) map[string]any {
		t.Helper()
		var gate *CoreGateError
		if !errors.As(err, &gate) || gate.Body["error"] != code || gate.Body["nodeName"] != "test-node" || gate.Error() == "" {
			t.Fatalf("want %s: got %v", code, err)
		}
		return gate.Body
	}
	allow := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	core := func(p string, awg *int) error { return CheckCore(ctx, tx, id, p, nil, awg) }
	renders := func(p string) error { return CheckRenderableCore(ctx, tx, id, p, nil) }
	three := 3
	allow(core("xray", nil))
	allow(renders("xray"))
	if got := need(core("amneziawg", &three), "AWG_AGENT_TOO_OLD"); got["neverReported"] != true {
		t.Fatal(got)
	}
	report(`{"cores":[{"name":"xray"},{"engine":"hysteria"}]}`)
	allow(renders("amneziawg"))
	allow(core("amneziawg", nil))
	if got := need(core("amneziawg", &three), "AWG_AGENT_TOO_OLD"); got["neverReported"] != false {
		t.Fatal(got)
	}
	report(`{"cores":[]}`)
	allow(core("xray", nil))
	if got := need(renders("tuic"), "PROFILE_DOES_NOT_RUN_ON_NODE"); got["canWait"] != true || !reflect.DeepEqual(got["reportedEngines"], []string{}) {
		t.Fatal(got)
	}
	report(`{"cores":[{"engine":"hysteria"},{"engine":"xray"},{"engine":"hysteria"},{"engine":"naive","installed":false}]}`)
	if got := need(renders("amneziawg"), "PROFILE_DOES_NOT_RUN_ON_NODE"); got["canWait"] != false || !reflect.DeepEqual(got["reportedEngines"], []string{"hysteria", "xray"}) {
		t.Fatal(got)
	}
	sb := "singbox"
	allow(CheckCore(ctx, tx, id, "xray", &sb, nil))
	need(CheckRenderableCore(ctx, tx, id, "xray", &sb), "PROFILE_DOES_NOT_RUN_ON_NODE")
	report(`{"cores":[{"engine":"xray","installed":false}]}`)
	how := need(core("shadowsocks", nil), "CORE_NOT_ON_NODE")["howToInstall"].(map[string]any)
	if how["why"] != "no-arch" || how["pinned"] != false {
		t.Fatal(how)
	}
	report(`{"arch":"amd64","cores":[{"engine":"xray","installed":false}]}`)
	how = need(core("shadowsocks", nil), "CORE_NOT_ON_NODE")["howToInstall"].(map[string]any)
	if how["pinned"] != true || !strings.Contains(how["command"].(string), "XRAY_SHA256=") {
		t.Fatal(how)
	}
	exec("INSERT INTO xray_catalog_policies(catalog_id,recommended) VALUES ('xray','custom-build')")
	how = need(core("xray", nil), "CORE_NOT_ON_NODE")["howToInstall"].(map[string]any)
	if how["command"] != nil || how["why"] != "catalog" {
		t.Fatal(how)
	}
	exec(`UPDATE nodes SET core_versions='{"xray":"26.3.27"}'`)
	how = need(core("xray", nil), "CORE_NOT_ON_NODE")["howToInstall"].(map[string]any)
	if how["pinned"] != true {
		t.Fatal(how)
	}
	report(`{"cores":[{"engine":"xray","installed":false},{"engine":"xray","version":"   "},{"engine":"xray","version":" v26.9.8 "}]}`)
	got := need(core("xray", nil), "CORE_VERSION_REFUSED")
	if got["verdict"] != "known-bad" || got["version"] != "v26.9.8" {
		t.Fatal(got)
	}
	report(`{"cores":[{"engine":"xray","version":"26.8.0"}]}`)
	if got := need(core("xray", nil), "CORE_VERSION_REFUSED"); got["verdict"] != "above-ceiling" {
		t.Fatal(got)
	}
	report(`{"cores":[{"engine":"xray","version":"26.7.28-custom"}]}`)
	allow(core("xray", nil))
	report(`{"cores":[{"name":"amneziawg","engine":"amneziawg","version":"3.1","toolsVersion":"2.9","awgProtocol":1}]}`)
	if got := need(core("amneziawg", &three), "CORE_VERSION_REFUSED"); got["component"] != "amneziawg-tools" {
		t.Fatal(got)
	}
	report(`{"cores":[{"name":"amneziawg","awgProtocol":1,"awgGenerations":[3]}]}`)
	need(core("amneziawg", &three), "AWG_PROTOCOL_MISMATCH")
	allow(core("amneziawg", nil))
	report(`{"cores":[{"name":"amneziawg","awgProtocol":3,"awgGenerations":[1,3]}]}`)
	allow(core("amneziawg", &three))
	report(`{"cores":[{"name":"amneziawg","engine":"amneziawg","installed":false,"awgProtocol":1}]}`)
	need(core("amneziawg", &three), "CORE_NOT_ON_NODE")
	report(`{"cores":[{"reservedPorts":[{"port":1000,"transport":"tcp","owner":"first"},{"port":1000,"transport":"udp","owner":"other"}]},{"reservedPorts":[{"port":1000,"transport":"tcp","owner":"first"}]}]}`)
	exec(`UPDATE nodes SET chain_status='{"reservedPorts":[{"port":1000,"transport":"tcp","owner":"chain"},{"port":2000,"transport":"tcp","owner":"skip"}]}'`)
	owners, err := ReservedPortOwners(ctx, tx, id, 1000, "tcp")
	if err != nil || !slices.Equal(owners, []string{"first", "first", "chain"}) {
		t.Fatalf("owners %v: %v", owners, err)
	}
	report(`{"cores":[{"reservedPorts":null},{}]}`)
	exec(`UPDATE nodes SET chain_status='{"reservedPorts":null}'`)
	owners, err = ReservedPortOwners(ctx, tx, id, 1000, "tcp")
	if err != nil || len(owners) != 0 {
		t.Fatalf("legacy empty ports %v: %v", owners, err)
	}
	exec("UPDATE nodes SET deleted_at=now()")
	if _, err := NodeName(ctx, tx, id); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	if err := core("xray", nil); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
}
func TestHostCreationNodeSerializesEditors(t *testing.T) {
	ctx := t.Context()
	a, b := coreGateConn(t), coreGateConn(t)
	id := uuid.New()
	schema := pgx.Identifier{"host_gate_" + strings.ReplaceAll(id.String(), "-", "")}.Sanitize()
	if _, e := a.Exec(ctx, "CREATE SCHEMA "+schema); e != nil {
		t.Fatal(e)
	}
	defer a.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
	if _, e := a.Exec(ctx, "CREATE TABLE "+schema+".nodes AS SELECT id,name,deleted_at FROM public.nodes WITH NO DATA"); e != nil {
		t.Fatal(e)
	}
	if _, e := a.Exec(ctx, "INSERT INTO "+schema+".nodes(id,name) VALUES($1,'synthetic')", id); e != nil {
		t.Fatal(e)
	}
	open := func(c *pgx.Conn) pgx.Tx {
		t.Helper()
		tx, e := c.Begin(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = tx.Exec(ctx, "SET LOCAL search_path TO "+schema+"; SET LOCAL lock_timeout='150ms'"); e != nil {
			t.Fatal(e)
		}
		return tx
	}
	tx := open(a)
	defer tx.Rollback(ctx)
	if _, e := NodeName(ctx, tx, id); e != nil {
		t.Fatal(e)
	}
	other := open(b)
	_, err := NodeName(ctx, other, id)
	_ = other.Rollback(ctx)
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "55P03" {
		t.Fatalf("competing editor: %v", err)
	}
	if e := tx.Rollback(ctx); e != nil {
		t.Fatal(e)
	}
	other = open(b)
	defer other.Rollback(ctx)
	if _, e := NodeName(ctx, other, id); e != nil {
		t.Fatal(e)
	}
}

func TestAWG3DeviceCoreReport(t *testing.T) {
	const good = `{"name":"amneziawg","engine":"amneziawg","installed":true,"awgProtocol":3,"awgGenerations":[1,3]}`
	for _, tc := range []struct {
		name, rows string
		want       bool
	}{
		{"single", good, true},
		{"other cores", `{"name":"xray"},` + good, true},
		{"duplicate", good + "," + good, false},
		{"contradiction", good + "," + strings.Replace(good, "true", "false", 1), false},
		{"engine mismatch", strings.Replace(good, `"engine":"amneziawg"`, `"engine":"other"`, 1), false},
		{"string generation", strings.Replace(good, `:3,`, `:"3",`, 1), false},
		{"absent module", strings.Replace(good, "true", "false", 1), false},
		{"empty", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, err := readFacts("test", "amneziawg", false, nil, []byte(`{"cores":[`+tc.rows+`]}`), nil)
			if err != nil || f.confirmedAWG3() != tc.want {
				t.Fatal("unexpected generation confirmation")
			}
		})
	}
}
