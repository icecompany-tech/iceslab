package nodecreate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodeinput"
)

type issueFunc func(context.Context, pgx.Tx, MaterialRequest) (Materials, error)

func (f issueFunc) Issue(c context.Context, tx pgx.Tx, m MaterialRequest) (Materials, error) {
	return f(c, tx, m)
}

type effectFunc func(context.Context, pgx.Tx, uuid.UUID, string) error

func (f effectFunc) EnqueueNodeCreated(c context.Context, tx pgx.Tx, id uuid.UUID, n string) error {
	return f(c, tx, id, n)
}

type fixture struct {
	t      *testing.T
	db     *pgxpool.Pool
	prefix string
}

func testFixture(t *testing.T) *fixture {
	t.Helper()
	dsn := os.Getenv("NODE_CREATE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires dedicated migrated NODE_CREATE_TEST_DATABASE_URL")
	}
	db, e := pgxpool.New(t.Context(), dsn)
	if e != nil {
		t.Fatal("open test database")
	}
	t.Cleanup(db.Close)
	f := &fixture{t, db, "nc-" + uuid.NewString()}
	ctx := t.Context()
	var ok bool
	if e := db.QueryRow(ctx, `SELECT to_regclass('nodes_name_active_key') IS NOT NULL AND to_regclass('nodes_address_active_key') IS NOT NULL`).Scan(&ok); e != nil || !ok {
		t.Fatal("test needs migrated PostgreSQL with active node unique indexes")
	}
	t.Cleanup(func() {
		if _, e := db.Exec(context.Background(), "DELETE FROM nodes WHERE name LIKE $1", f.prefix+"%"); e != nil {
			t.Error(e)
		}
	})
	return f
}
func (f *fixture) input(key string) nodeinput.Create {
	return nodeinput.Create{Name: f.prefix + key, Address: f.prefix + key + ".invalid", ConsumptionMultiplier: 1}
}
func (f *fixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, e := f.db.Exec(f.t.Context(), query, args...); e != nil {
		f.t.Fatal(e)
	}
}
func (f *fixture) count() int {
	f.t.Helper()
	var n int
	if e := f.db.QueryRow(f.t.Context(), "SELECT count(*) FROM nodes WHERE name LIKE $1", f.prefix+"%").Scan(&n); e != nil {
		f.t.Fatal(e)
	}
	return n
}
func fakeMaterials(c context.Context, tx pgx.Tx, r MaterialRequest) (Materials, error) {
	// A real same-transaction side effect, no certificate needed in this writer test.
	var expiry time.Time
	tok := uuid.NewString()
	if e := tx.QueryRow(c, `INSERT INTO node_bootstrap_tokens(id,node_id,token,expires_at) VALUES(gen_random_uuid(),$1,$2,now()+interval '15 minutes') RETURNING expires_at`, r.NodeID, tok).Scan(&expiry); e != nil {
		return Materials{}, e
	}
	return Materials{Payload: "fixture", Bootstrap: Bootstrap{Token: tok, ExpiresAt: expiry, Command: "fixture"}}, nil
}
func fakeEffects(c context.Context, tx pgx.Tx, id uuid.UUID, _ string) error {
	var ok bool
	if e := tx.QueryRow(c, "SELECT EXISTS(SELECT FROM node_bootstrap_tokens WHERE node_id=$1)", id).Scan(&ok); e != nil || !ok {
		return errors.New("missing transaction effect")
	}
	return nil
}
func mustReason(t *testing.T, e error, code, field string) {
	t.Helper()
	var r *Refusal
	if !errors.As(e, &r) || r.Code != code || field != "" && r.Field != field {
		t.Fatalf("expected %s/%s, got %v", code, field, e)
	}
}
func TestCreateNodeTransactions(t *testing.T) {
	f := testFixture(t)
	ctx := t.Context()
	in := f.input("-main")
	var seen MaterialRequest
	w := NewWriter(f.db, issueFunc(func(c context.Context, tx pgx.Tx, r MaterialRequest) (Materials, error) {
		seen = r
		return fakeMaterials(c, tx, r)
	}), effectFunc(fakeEffects))
	in.ConsumptionMultiplier = 1.2
	in.IntendedEngines = []string{"mtproto", "xray", "singbox"}
	in.Hardening = &nodeinput.Hardening{SSHAllowlist: []string{}}
	in.CoreRecipes = map[string]map[string]string{"tproxy-server": {"engine": "tproxy-server", "commit": strings.Repeat("a", 40)}}
	res, e := w.Create(ctx, in, "http://localhost")
	if e != nil {
		t.Fatal(e)
	}
	if res.Node.Status != "unknown" || res.Node.Protocol != "xray" || !res.Node.SingboxEngine || res.Node.ConsumptionMultiplierTenths != 12 || !slices.Equal(seen.IntendedEngines, []string{"xray", "singbox", "mtproto"}) || len(seen.HeartbeatSecret) != 32 || seen.NodeID != res.Node.ID || string(seen.Hardening) != "{\"sshAllowlist\":[]}" {
		t.Fatal("registration metadata mismatch")
	}
	var stored bool
	if e = f.db.QueryRow(ctx, `SELECT core_recipes->'tproxy-server'->>'revision'='1' AND heartbeat_secret=$2 FROM nodes WHERE id=$1`, res.Node.ID, seen.HeartbeatSecret).Scan(&stored); e != nil || !stored {
		t.Fatal("stored recipe or heartbeat differs")
	}
	in.CoreVersions = map[string]string{"xray": "invalid"}
	_, e = w.Create(ctx, in, "")
	mustReason(t, e, "CONFLICT", "name")
	in.Name += "-x"
	_, e = w.Create(ctx, in, "")
	mustReason(t, e, "CONFLICT", "address")
	in.Address += ".invalid"
	_, e = w.Create(ctx, in, "")
	mustReason(t, e, "CORE_VERSION_NOT_LISTED", "")
	in.CoreVersions = nil
	in.RegionID = new(uuid.NewString())
	_, e = w.Create(ctx, in, "")
	mustReason(t, e, "REFERENCED", "regionId")
	in.RegionID = nil
	for _, bad := range []*Writer{NewWriter(f.db, nil, nil), NewWriter(f.db, issueFunc(func(_ context.Context, _ pgx.Tx, _ MaterialRequest) (Materials, error) {
		return Materials{}, errors.New("sensitive fixture")
	}), effectFunc(fakeEffects)), NewWriter(f.db, issueFunc(fakeMaterials), effectFunc(func(context.Context, pgx.Tx, uuid.UUID, string) error { return errors.New("sensitive fixture") }))} {
		out, e := bad.Create(ctx, in, "")
		if e == nil || strings.Contains(e.Error(), "sensitive") || out.Node.ID != uuid.Nil || out.Materials.Payload != "" || f.count() != 1 {
			t.Fatal("write or material escaped rejected transaction")
		}
	}
	f.exec("UPDATE nodes SET deleted_at=now() WHERE id=$1", res.Node.ID)
	in.Name = res.Node.Name
	in.Address = res.Node.Address
	in.IntendedEngines = []string{}
	out, e := w.Create(ctx, in, "")
	if e != nil || out.Node.Protocol != "none" || out.Node.ID == res.Node.ID {
		t.Fatal("soft-deleted key reuse", e)
	}
}
func TestCreateNodeConcurrentUnique(t *testing.T) {
	for _, field := range []string{"name", "address"} {
		t.Run(field, func(t *testing.T) {
			f := testFixture(t)
			in := f.input("-a")
			other := f.input("-b")
			if field == "name" {
				other.Name = in.Name
			} else {
				other.Address = in.Address
			}
			ready := make(chan struct{})
			release := make(chan struct{})
			done := make(chan error, 1)
			first := NewWriter(f.db, issueFunc(func(ctx context.Context, tx pgx.Tx, r MaterialRequest) (Materials, error) {
				close(ready)
				select {
				case <-release:
				case <-ctx.Done():
					return Materials{}, ctx.Err()
				}
				return fakeMaterials(ctx, tx, r)
			}), effectFunc(fakeEffects))
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			go func() { _, e := first.Create(ctx, in, ""); done <- e }()
			select {
			case <-ready:
			case e := <-done:
				t.Fatal(e)
			case <-ctx.Done():
				t.Fatal("no first insert")
			}
			second := NewWriter(f.db, issueFunc(fakeMaterials), effectFunc(fakeEffects))
			next := make(chan error, 1)
			go func() { _, e := second.Create(ctx, other, ""); next <- e }()
			// Observe the second INSERT waiting on the first transaction before releasing it.
			locked := false
			for ctx.Err() == nil {
				e := f.db.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%-- name: AddNode%')`).Scan(&locked)
				if e != nil || locked {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			close(release)
			if e := <-done; e != nil || !locked {
				t.Fatal("first insert or lock observation", e)
			}
			mustReason(t, <-next, "CONFLICT", field)
			if f.count() != 1 {
				t.Fatal("non-atomic duplicate")
			}
		})
	}
}
func TestRedeemCurrentNodeAndCatalog(t *testing.T) {
	f := testFixture(t)
	ctx := t.Context()
	id := uuid.New()
	idstr := id.String()
	version := "1.10.19"
	sha := strings.Repeat("a", 64)
	f.exec("INSERT INTO core_catalog_entries(id,name,name_key,adapter,source) VALUES($1,$2::text,$2::text,'singbox','custom')", id, f.prefix)
	t.Cleanup(func() { f.db.Exec(context.Background(), "DELETE FROM core_catalog_entries WHERE id=$1", id) })
	f.exec("INSERT INTO xray_catalog_policies(catalog_id) VALUES($1)", idstr)
	t.Cleanup(func() {
		f.db.Exec(context.Background(), "DELETE FROM xray_catalog_policies WHERE catalog_id=$1", idstr)
	})
	f.exec(`INSERT INTO xray_catalog_versions(catalog_id,version,origin,visibility,tag,assets) VALUES($1,$2,'custom','always','v1',jsonb_build_array(jsonb_build_object('arch','amd64','file','asset','url','https://github.com/test/example/releases/download/v1/asset','verified',true,'sha256',$3::text,'issue',null)))`, idstr, version, sha)
	w := NewWriter(f.db, issueFunc(fakeMaterials), effectFunc(fakeEffects))
	in := f.input("-custom")
	pin := idstr + "@" + version
	in.CoreVersions = map[string]string{"singbox": pin}
	out, e := w.Create(ctx, in, "")
	if e != nil {
		t.Fatal(e)
	}
	redeem := func(id uuid.UUID) (MaterialRequest, error) {
		tx, e := f.db.Begin(ctx)
		if e != nil {
			t.Fatal(e)
		}
		defer tx.Rollback(ctx)
		return RedeemMaterial(ctx, tx, id, "https://localhost")
	}
	f.exec("UPDATE xray_catalog_policies SET recommended=$2 WHERE catalog_id=$1", idstr, version)
	f.exec("UPDATE nodes SET core_versions=jsonb_build_object('singbox',$2::text) WHERE id=$1", out.Node.ID, idstr+"@")
	_, err := redeem(out.Node.ID)
	mustReason(t, err, "CORE_VERSION_NOT_LISTED", "")
	f.exec("UPDATE nodes SET core_versions=jsonb_build_object('singbox',$2::text) WHERE id=$1", out.Node.ID, pin)
	f.exec("UPDATE xray_catalog_versions SET visibility='hidden' WHERE catalog_id=$1", idstr)
	fresh := f.input("-new")
	fresh.CoreVersions = in.CoreVersions
	_, e = w.Create(ctx, fresh, "")
	mustReason(t, e, "CORE_VERSION_NOT_LISTED", "")
	f.exec(`UPDATE nodes SET intended_engines='{}',protocol='tuic',singbox_engine=false,status='disabled',core_versions=core_versions||'{"oldField":"ignored","mtg":32}'::jsonb WHERE id=$1`, out.Node.ID)
	r, e := redeem(out.Node.ID)
	if e != nil || !slices.Equal(r.IntendedEngines, []string{"singbox"}) {
		t.Fatal("legacy engine or hidden historical pin", e)
	}
	var inst map[string]release
	if json.Unmarshal(r.CoreVersions, &inst) != nil || inst["singbox"].Version != version || inst["singbox"].Assets["amd64"].SHA != sha {
		t.Fatal("resolved release mismatch")
	}
	f.exec("UPDATE xray_catalog_versions SET assets='[]' WHERE catalog_id=$1", idstr)
	r, e = redeem(out.Node.ID)
	mustReason(t, e, "CORE_VERSION_NOT_LISTED", "")
	if len(r.HeartbeatSecret) != 0 {
		t.Fatal("failed redeem leaked material")
	}
	f.exec("UPDATE nodes SET core_versions='{}',core_recipes='{\"naive\":{\"revision\":1,\"recipe\":{}}}' WHERE id=$1", out.Node.ID)
	if _, e = redeem(out.Node.ID); e == nil {
		t.Fatal("invalid stored recipe accepted")
	}
	f.exec("UPDATE nodes SET deleted_at=now() WHERE id=$1", out.Node.ID)
	_, e = redeem(out.Node.ID)
	mustReason(t, e, "NOT_FOUND", "")
	_, e = redeem(uuid.New())
	mustReason(t, e, "NOT_FOUND", "")
}

func TestCreateOnlyConsultsRelevantHysteriaRecommendation(t *testing.T) {
	f := testFixture(t)
	ctx := t.Context()
	// Only this connection sees the intentionally unavailable recommendation.
	cfg := f.db.Config()
	cfg.MaxConns = 1
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, e := conn.Exec(ctx, "CREATE TEMP TABLE core_release_sources(engine text,recommended text); INSERT INTO core_release_sources VALUES('hysteria','missing-fixture')")
		return e
	}
	pool, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer pool.Close()
	w := NewWriter(pool, issueFunc(fakeMaterials), effectFunc(fakeEffects))
	in := f.input("-none")
	in.IntendedEngines = []string{}
	out, e := w.Create(ctx, in, "")
	if e != nil || out.Node.Protocol != "none" {
		t.Fatal("agent-only consulted unused recommendation", e)
	}
	in = f.input("-hy")
	in.IntendedEngines = []string{"hysteria"}
	_, e = w.Create(ctx, in, "")
	mustReason(t, e, "RELEASE_UNAVAILABLE", "")
	if f.count() != 1 {
		t.Fatal("failed recommendation created a row")
	}
	m, e := readManifest()
	if e != nil {
		t.Fatal(e)
	}
	if _, e = pool.Exec(ctx, "UPDATE pg_temp.core_release_sources SET recommended=$1", m["hysteria"].Pinned); e != nil {
		t.Fatal(e)
	}
	out, e = w.Create(ctx, in, "")
	if e != nil || out.Node.Protocol != "hysteria" {
		t.Fatal("valid recommendation refused", e)
	}
}

func TestCreateReportsBadVersionsInRequestOrder(t *testing.T) {
	f := testFixture(t)
	w := NewWriter(f.db, issueFunc(fakeMaterials), effectFunc(fakeEffects))
	for _, fields := range [][]string{{"caddy-naive", "amneziawg-tools", "hysteria"}, {"hysteria", "caddy-naive", "amneziawg-tools"}} {
		pairs := make([]string, 0, len(fields))
		for _, k := range fields {
			pairs = append(pairs, fmt.Sprintf("%q:%q", k, "9.9.9"))
		}
		body := fmt.Sprintf(`{"name":%q,"address":"fixture-order.invalid","coreVersions":{%s}}`, f.prefix, strings.Join(pairs, ","))
		in, e := nodeinput.Parse([]byte(body))
		if e != nil {
			t.Fatal(e)
		}
		_, e = w.Create(t.Context(), in, "")
		var refusal *Refusal
		if !errors.As(e, &refusal) || refusal.Code != "CORE_VERSION_NOT_LISTED" || len(refusal.Problems) != len(fields) {
			t.Fatal("missing version refusals", e)
		}
		for i, k := range fields {
			if !strings.HasPrefix(refusal.Problems[i], k+": ") {
				t.Fatalf("problem %d must name %s", i, k)
			}
		}
		if refusal.Message != "Core versions refused: "+strings.Join(refusal.Problems, "; ") || f.count() != 0 {
			t.Fatal("combined refusal or persistence mismatch")
		}
	}
}

func TestCatalogSelectionAndHysteriaAssetsOnCreateAndRedeem(t *testing.T) {
	f := testFixture(t)
	ctx := t.Context()
	m, e := readManifest()
	if e != nil {
		t.Fatal(e)
	}
	var issued map[string]release
	issuer := issueFunc(func(c context.Context, tx pgx.Tx, r MaterialRequest) (Materials, error) {
		if e := json.Unmarshal(r.CoreVersions, &issued); e != nil {
			return Materials{}, e
		}
		return fakeMaterials(c, tx, r)
	})
	w := NewWriter(f.db, issuer, effectFunc(fakeEffects))
	in := f.input("-stored")
	existing, e := w.Create(ctx, in, "")
	if e != nil {
		t.Fatal(e)
	}
	redeem := func() (MaterialRequest, error) {
		tx, e := f.db.Begin(ctx)
		if e != nil {
			t.Fatal(e)
		}
		defer tx.Rollback(ctx)
		return RedeemMaterial(ctx, tx, existing.Node.ID, "")
	}
	badPin := "xray@" + *m["xray"].Pinned
	in = f.input("-bad")
	in.CoreVersions = map[string]string{"xray": badPin}
	_, e = w.Create(ctx, in, "")
	var refused *Refusal
	if !errors.As(e, &refused) || !slices.Equal(refused.Problems, []string{"xray: unknown catalogue"}) || f.count() != 1 {
		t.Fatal("non-UUID selection admitted on create", e)
	}
	f.exec("UPDATE nodes SET core_versions=jsonb_build_object('xray',$2::text) WHERE id=$1", existing.Node.ID, badPin)
	_, e = redeem()
	if !errors.As(e, &refused) || refused.Code != "CORE_VERSION_NOT_LISTED" || !strings.HasPrefix(refused.Message, "INVALID_CATALOG_SELECTION.") {
		t.Fatal("non-UUID selection admitted on redeem", e)
	}
	key := uuid.New()
	label := f.prefix + "-release"
	version := "2.6.3+build..1"
	f.exec(`INSERT INTO catalog_releases(id,engine,label,version,origin,tag,repository,published,manifest)
 VALUES($1,'hysteria',$2,$3,'github',NULL,'test/release',true,jsonb_build_array(jsonb_build_object('arch','amd64','file','fixture','sha256',$4::text,'verified',true)))`, key, label, version, strings.Repeat("d", 64))
	t.Cleanup(func() {
		if _, err := f.db.Exec(context.Background(), "DELETE FROM catalog_releases WHERE id=$1", key); err != nil {
			t.Error(err)
		}
	})
	in.CoreVersions = map[string]string{"hysteria": label}
	_, e = w.Create(ctx, in, "")
	mustReason(t, e, "CORE_VERSION_NOT_LISTED", "")
	if f.count() != 1 {
		t.Fatal("absent tag accepted")
	}
	f.exec("UPDATE nodes SET core_versions=jsonb_build_object('hysteria',$2::text) WHERE id=$1", existing.Node.ID, label)
	_, e = redeem()
	if !errors.As(e, &refused) || refused.Code != "CORE_VERSION_NOT_LISTED" || !strings.HasPrefix(refused.Message, "ARTIFACT_URL_REQUIRED.") {
		t.Fatal("missing release tag replaced by label", e)
	}
	// With an explicit verified URL a missing upstream tag is fine. The release
	// label is used for the payload display tag only; build metadata is retained.
	const u = "https://github.com/test/release/releases/download/v2.6.3/fixture"
	f.exec("UPDATE catalog_releases SET manifest=jsonb_set(manifest,'{0,url}',to_jsonb($2::text)) WHERE id=$1", key, u)
	_, e = w.Create(ctx, in, "")
	if e != nil {
		t.Fatal(e)
	}
	r, e := redeem()
	if e != nil {
		t.Fatal(e)
	}
	var got map[string]release
	if json.Unmarshal(r.CoreVersions, &got) != nil {
		t.Fatal("invalid release JSON")
	}
	for _, row := range []release{issued["hysteria"], got["hysteria"]} {
		if row.Version != version || row.Tag != label || row.Assets["amd64"].URL != u {
			t.Fatal("build metadata or URL changed")
		}
	}
}
