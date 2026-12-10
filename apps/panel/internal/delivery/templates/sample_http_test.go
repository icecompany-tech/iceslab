package templates

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

// When invoked as the test-only core binary, accept valid JSON and reject the
// explicitly marked second configuration. Runs the production exec/file path.
func TestMain(m *testing.M) {
	if os.Getenv("ICESLAB_TEMPLATE_CORE_FIXTURE") == "yes" && len(os.Args) == 4 && (os.Args[1] == "-test" || os.Args[1] == "check") && os.Args[2] == "-c" {
		b, e := os.ReadFile(os.Args[3])
		if e != nil || !json.Valid(b) {
			os.Exit(3)
		}
		if strings.Contains(string(b), "fixture-reject") {
			_, _ = os.Stderr.WriteString("synthetic rejection")
			os.Exit(2)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}
func TestTemplateCoreVerdicts(t *testing.T) {
	self, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	t.Setenv("XRAY_BIN", self)
	t.Setenv("SINGBOX_BIN", self)
	t.Setenv("ICESLAB_TEMPLATE_CORE_FIXTURE", "yes")
	got, interrupted, e := checkCore(t.Context(), "xray-json-array", []json.RawMessage{json.RawMessage("{}"), json.RawMessage(`{"fixture-reject":true}`)})
	if e != nil || interrupted || got.OK == nil || *got.OK || got.Message != "element 2: synthetic rejection" {
		t.Fatalf("wrong refusal: %+v, %v", got, e)
	}
	got, interrupted, e = checkCore(t.Context(), "singbox", []json.RawMessage{json.RawMessage("{}")})
	if e != nil || interrupted || got.OK == nil || !*got.OK || got.Message != "" {
		t.Fatal("valid configuration refused", got, e)
	}
}
func TestTemplateSampleHTTP(t *testing.T) {
	t.Setenv("XRAY_BIN", "")
	s, db := fixture(t)
	cfg := huma.DefaultConfig("fixture", "1")
	cfg.CreateHooks = nil
	mux := http.NewServeMux()
	g := huma.NewGroup(humago.New(mux, cfg))
	g.UseMiddleware(httpjson.ParseBody)
	RegisterSamples(g, s)
	get := httptest.NewRecorder()
	mux.ServeHTTP(get, httptest.NewRequest("GET", base+"/"+defaults()[0].ID+"/preview", nil))
	if get.Code != 200 || get.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("preview status or caching", get.Code)
	}
	var v samplePreview
	if e := json.Unmarshal(get.Body.Bytes(), &v); e != nil || v.CurrentRevision != 1 || !strings.Contains(v.Rendered, "dry-run-") {
		t.Fatal("invalid preview representation", e)
	}
	run := func(want int, body string) {
		t.Helper()
		res := httptest.NewRecorder()
		r := httptest.NewRequest("POST", base+"/dry-run", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		mux.ServeHTTP(res, r)
		if res.Code != want {
			t.Fatalf("dry run status %d/%d: %s", res.Code, want, res.Body.String())
		}
		if want == 200 {
			var out sampleResult
			if e := json.Unmarshal(res.Body.Bytes(), &out); e != nil || out.Check.OK != nil || out.OK == nil || *out.OK || len(out.Warnings) != 1 || out.Warnings[0].Code != "NO_GROUP_HOLDS_NODE" {
				t.Fatal("null core verdict and missing-group warnings", e)
			}
		}
	}
	run(200, `{"type":"mihomo","body":"{}"}`)
	run(400, `{"type":"unknown","body":"{}"}`)
	run(400, `{"type":"singbox","body":"{"}`)
	if _, e := db.Exec(t.Context(), "DROP TABLE subscription_template_checks"); e != nil {
		t.Fatal(e)
	}
	run(200, `{"type":"mihomo","body":"{}"}`)
}
