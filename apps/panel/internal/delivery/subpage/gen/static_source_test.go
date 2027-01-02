package gen

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "..", "..", "..", ".."))
}

func TestReadPreservesGeneratedSubpageFragments(t *testing.T) {
	root := repoRoot(t)
	pageCSSLines, err := Read(filepath.Join(root, "packages", "shared", "src", "subpage", "page-css.json"))
	if err != nil {
		t.Fatal(err)
	}
	qrLines, err := Read(filepath.Join(root, "packages", "shared", "src", "subpage", "qrcodegen-min.json"))
	if err != nil {
		t.Fatal(err)
	}
	css := JoinLF(pageCSSLines)
	qr := JoinLF(qrLines)
	if !strings.HasSuffix(css, "\n") || !strings.HasSuffix(qr, "\n") {
		t.Fatal("static fragments must retain terminal newlines")
	}
	assetCSS, err := os.ReadFile(filepath.Join(root, "apps", "panel", "internal", "delivery", "subpage", "assets", "page.css"))
	if err != nil {
		t.Fatal(err)
	}
	if string(assetCSS) != css {
		t.Fatalf("PAGE_CSS differs from generated page.css: source=%d asset=%d", len(css), len(assetCSS))
	}
	assetQR, err := os.ReadFile(filepath.Join(root, "apps", "panel", "internal", "delivery", "subpage", "assets", "qr.js"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(assetQR), qr+"\n") {
		t.Fatal("QRCODEGEN_MIN is not the unchanged prefix of generated qr.js")
	}
}

func TestReadRejectsIncompleteSource(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "source.json")
	if err := os.WriteFile(path, []byte(`[]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(path); err == nil {
		t.Fatal("expected incomplete arrays to be rejected")
	}
}

func TestRenderQRMatchesCommittedAssets(t *testing.T) {
	root := repoRoot(t)
	qrcodegenLines, err := Read(filepath.Join(root, "packages", "shared", "src", "subpage", "qrcodegen-min.json"))
	if err != nil {
		t.Fatal(err)
	}
	source, err := ReadQRDrawer(filepath.Join(root, "packages", "shared", "src", "subpage", "qr-drawer.json"))
	if err != nil {
		t.Fatal(err)
	}
	qrScript, err := RenderQRScript(JoinLF(qrcodegenLines), source)
	if err != nil {
		t.Fatal(err)
	}
	assetQR, err := os.ReadFile(filepath.Join(root, "apps", "panel", "internal", "delivery", "subpage", "assets", "qr.js"))
	if err != nil {
		t.Fatal(err)
	}
	if string(assetQR) != qrScript {
		t.Fatalf("Go QR output differs from committed qr.js: generated=%d asset=%d", len(qrScript), len(assetQR))
	}
	license, err := os.ReadFile(filepath.Join(root, "apps", "panel", "internal", "delivery", "subpage", "assets", "QR-LICENSE.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(license) != RenderQRLicense(source) {
		t.Fatalf("Go QR license differs from committed asset: generated=%d asset=%d", len(RenderQRLicense(source)), len(license))
	}
}

func TestRenderQRRejectsUnresolvedPlaceholder(t *testing.T) {
	source := QRDrawerSource{
		SidePxFunction: "function qrSidePx(){}",
		PerModule:      3,
		MinPx:          240,
		MaxPx:          520,
		DrawerLines:    []string{"__QR_UNKNOWN__", ""},
		LicenseLines:   []string{"license", ""},
	}
	if _, err := RenderQRScript("encoder\n", source); err == nil {
		t.Fatal("expected unresolved QR placeholder to be rejected")
	}
}

func TestRenderPageScriptMatchesBothLocales(t *testing.T) {
	root := repoRoot(t)
	source, err := ReadPageScript(filepath.Join(root, "packages", "shared", "src", "subpage", "page-script.json"))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		lang   string
		locale PageScriptLocale
		asset  string
	}{
		{lang: "en", locale: PageScriptLocale{Copied: "Copied", HideAll: "Hide", ShowAll: "Show"}, asset: "client-en.js"},
		{lang: "ru", locale: PageScriptLocale{Copied: "Скопировано", HideAll: "Скрыть", ShowAll: "Показать"}, asset: "client-ru.js"},
	}
	for _, tc := range cases {
		t.Run(tc.lang, func(t *testing.T) {
			rendered, err := RenderPageScript(source, tc.locale, "__SUBPAGE_URL__")
			if err != nil {
				t.Fatal(err)
			}
			asset, err := os.ReadFile(filepath.Join(root, "apps", "panel", "internal", "delivery", "subpage", "assets", tc.asset))
			if err != nil {
				t.Fatal(err)
			}
			if rendered != string(asset) {
				t.Fatalf("Go %s pageScript differs from committed asset: generated=%d asset=%d", tc.lang, len(rendered), len(asset))
			}
		})
	}
}

func TestRenderPageScriptEscapesURLAndKeepsFilters(t *testing.T) {
	root := repoRoot(t)
	source, err := ReadPageScript(filepath.Join(root, "packages", "shared", "src", "subpage", "page-script.json"))
	if err != nil {
		t.Fatal(err)
	}
	subURL := `https://example.test/sub/quo"te?protocols=xray&format=clash#frag<unsafe>`
	rendered, err := RenderPageScript(source, PageScriptLocale{Copied: `C<opied>`, HideAll: "Hide", ShowAll: "Show"}, subURL)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rendered, `</script>`) || strings.Contains(rendered, `<unsafe>`) {
		t.Fatal("inline pageScript leaked an unsafe literal")
	}
	if !strings.Contains(rendered, `https://example.test/sub/quo\"te?protocols=xray&format=clash#frag\u003cunsafe>`) {
		t.Fatal("URL filters or safe URL escaping were not preserved")
	}
	if strings.Count(rendered, `C\u003copied>`) != 7 {
		t.Fatalf("copied label replacement count = %d, want 7", strings.Count(rendered, `C\u003copied>`))
	}
}

func TestRenderPageScriptRejectsUnresolvedMarker(t *testing.T) {
	source := PageScriptSource{
		WithProtocolsFunction: "function withProtocols(){}",
		NoTransfer:            []string{"router"},
		ProtocolOrder:         []string{"xray"},
		TemplateLines:         []string{"__PAGE_UNKNOWN__", ""},
	}
	if _, err := RenderPageScript(source, PageScriptLocale{Copied: "Copied", HideAll: "Hide", ShowAll: "Show"}, "https://example.test"); err == nil {
		t.Fatal("expected unresolved pageScript marker to be rejected")
	}
}
