package gen

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestProjectPageAppsMatchesCommittedRegistry(t *testing.T) {
	root := repoRoot(t)
	source, err := ReadPageCatalog(filepath.Join(root, "packages", "shared", "src", "subpage", "page-catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	projected, err := ProjectPageApps(source)
	if err != nil {
		t.Fatal(err)
	}
	registryBytes, err := os.ReadFile(filepath.Join(root, "apps", "panel", "internal", "delivery", "subpage", "assets", "registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	var registry struct {
		Apps          []PageAppProjection `json:"apps"`
		PlatformGlyph map[string]string   `json:"platformGlyph"`
		PlatformOrder []string            `json:"platformOrder"`
		PlatformLabel map[string]string   `json:"platformLabel"`
		AppMark       map[string]string   `json:"appMark"`
	}
	if err := json.Unmarshal(registryBytes, &registry); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(projected, registry.Apps) {
		t.Fatalf("catalog app projection differs from registry: got %d apps, registry has %d", len(projected), len(registry.Apps))
	}
	if !reflect.DeepEqual(source.PlatformGlyph, registry.PlatformGlyph) || !reflect.DeepEqual(source.PlatformOrder, registry.PlatformOrder) || !reflect.DeepEqual(source.PlatformLabel, registry.PlatformLabel) || !reflect.DeepEqual(source.AppMark, registry.AppMark) {
		t.Fatal("catalog platform/icon references differ from registry")
	}
}

func TestProjectPageAppsPreservesSpecialCharactersAndRejectsUnknowns(t *testing.T) {
	source := PageCatalogSource{
		Clients: map[string]CatalogClient{
			"demo": {Name: `A<&"`, Platforms: []string{"router"}, Site: "https://example.test/?q=<&\""},
		},
		Apps:          []CatalogApp{{ID: "demo", Protocols: []string{"xray"}, Action: CatalogAction{Kind: "manual"}}},
		PlatformOrder: []string{"router"},
	}
	projected, err := ProjectPageApps(source)
	if err != nil {
		t.Fatal(err)
	}
	if projected[0].Name != `A<&"` || projected[0].Site != "https://example.test/?q=<&\"" {
		t.Fatal("special characters were changed in projection")
	}
	source.Apps = append(source.Apps, CatalogApp{ID: "missing", Protocols: []string{"xray"}, Action: CatalogAction{Kind: "manual"}})
	if _, err := ProjectPageApps(source); err == nil {
		t.Fatal("expected unknown client to be rejected")
	}
}

func TestProjectPageAppsRejectsDuplicateIDs(t *testing.T) {
	source := PageCatalogSource{
		Clients:       map[string]CatalogClient{"demo": {Name: "Demo", Platforms: []string{"router"}}},
		Apps:          []CatalogApp{{ID: "demo", Protocols: []string{"xray"}, Action: CatalogAction{Kind: "manual"}}, {ID: "demo", Protocols: []string{"xray"}, Action: CatalogAction{Kind: "manual"}}},
		PlatformOrder: []string{"router"},
	}
	if _, err := ProjectPageApps(source); err == nil {
		t.Fatal("expected duplicate app IDs to be rejected")
	}
}
