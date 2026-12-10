package nodecreate

import (
	"context"
	"encoding/json"
	"github.com/jackc/pgx/v5"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodeinput"
)

func TestEngineIntent(t *testing.T) {
	for _, tc := range []struct {
		in   nodeinput.Create
		want []string
	}{
		{nodeinput.Create{}, []string{"xray"}}, {nodeinput.Create{IntendedEngines: []string{}}, []string{}}, {nodeinput.Create{Protocol: new("shadowsocks"), SingboxEngine: new(true)}, []string{"xray", "singbox"}}, {nodeinput.Create{Protocol: new("tuic"), SingboxEngine: new(false)}, []string{}}, {nodeinput.Create{Protocol: new("hysteria"), IntendedEngines: []string{"mtproto", "singbox"}}, []string{"singbox", "mtproto"}},
	} {
		out, e := engines(tc.in)
		if e != nil || !slices.Equal(out, tc.want) || out == nil {
			t.Fatal("engine intent mismatch", e)
		}
	}
	_, e := engines(nodeinput.Create{IntendedEngines: []string{}, SingboxEngine: new(true)})
	mustReason(t, e, "INVALID_ENGINES", "singboxEngine")
}
func TestPrimaryVisibleArchitectures(t *testing.T) {
	m, e := readManifest()
	if e != nil {
		t.Fatal(e)
	}
	sha := strings.Repeat("a", 64)
	c := catalog{}
	row := func(v, arch string) versionRow {
		return versionRow{CatalogID: "singbox", Version: v, Tag: "v" + v, Origin: "auto", Repository: "example/release", Visibility: "auto", Assets: []rowAsset{{Arch: arch, File: "asset", SHA: sha, Verified: true}}}
	}
	c.Versions = []versionRow{row("1.15.0", "amd64"), row("1.15.1", "arm64"), row("1.15.2", "amd64")}
	run := func(v string, assign bool) error {
		_, _, e := c.resolve(m, map[string]string{"singbox": v}, func() ([]string, error) { return nil, nil }, assign)
		return e
	}
	if run("1.15.0", true) == nil || run("1.15.2", true) != nil || run("1.15.1", true) != nil {
		t.Fatal("visibility not evaluated separately per architecture")
	}
	c.Policies = map[string]*string{"singbox": new("1.15.0")}
	if e = run("1.15.0", true); e != nil {
		t.Fatal(e)
	}
	c.Versions[0].Assets[0].Issue = "UPSTREAM_CHANGED"
	if e = run("1.15.0", false); e == nil {
		t.Fatal("redeem accepted changed artifact")
	}
	if canonicalAsset("example/repo", "app/v1+dev", "file", "") != "https://github.com/example/repo/releases/download/app%2Fv1%2Bdev/file" {
		t.Fatal("tag URL differs")
	}
	if canonicalAsset("", "", "", "https://example.invalid/releases/download/v1/file") != "" {
		t.Fatal("unapproved release origin")
	}
}
func TestPublishedHysteriaCreateAndRedeem(t *testing.T) {
	f := testFixture(t)
	ctx := t.Context()
	id := uuid.New()
	digest := strings.Repeat("b", 64)
	f.exec(`INSERT INTO catalog_releases(id,engine,label,version,origin,tag,repository,published,manifest)
 VALUES($1,'hysteria',$2,'2.13.0','github','app/v2.13.0','example/release',true,jsonb_build_array(jsonb_build_object('arch','arm64','file','core','sha256',$3::text,'verified',false)))`, id, f.prefix, digest)
	t.Cleanup(func() {
		_, e := f.db.Exec(context.Background(), "DELETE FROM catalog_releases WHERE id=$1", id)
		if e != nil {
			t.Error(e)
		}
	})
	var issued map[string]release
	issuer := issueFunc(func(ctx context.Context, tx pgx.Tx, r MaterialRequest) (Materials, error) {
		if e := json.Unmarshal(r.CoreVersions, &issued); e != nil {
			return Materials{}, e
		}
		return fakeMaterials(ctx, tx, r)
	})
	w := NewWriter(f.db, issuer, effectFunc(fakeEffects))
	in := f.input("-hy")
	in.CoreVersions = map[string]string{"hysteria": f.prefix}
	in.IntendedEngines = []string{"hysteria"}
	result, e := w.Create(ctx, in, "")
	if e != nil {
		t.Fatal(e)
	}
	hy := issued["hysteria"]
	if !hy.Catalog || hy.Assets["arm64"].SHA != digest || hy.Assets["arm64"].URL != "https://github.com/example/release/releases/download/app%2Fv2.13.0/core" {
		t.Fatal("Hysteria catalog result")
	}
	f.exec("UPDATE catalog_releases SET issue='UPSTREAM_CHANGED' WHERE id=$1", id)
	in.Name += "2"
	in.Address += "2"
	_, e = w.Create(ctx, in, "")
	mustReason(t, e, "CORE_VERSION_NOT_LISTED", "")
	f.exec("UPDATE catalog_releases SET published=false WHERE id=$1", id)
	tx, e := f.db.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback(ctx)
	_, e = RedeemMaterial(ctx, tx, result.Node.ID, "")
	mustReason(t, e, "CORE_VERSION_NOT_LISTED", "")
}
