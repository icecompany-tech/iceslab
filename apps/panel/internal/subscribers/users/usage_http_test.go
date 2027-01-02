package users

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"

	metering "github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract"
)

func usageAPI(f *fake) http.Handler {
	mux := http.NewServeMux()
	cfg := huma.DefaultConfig("usage test", "test")
	cfg.CreateHooks = nil
	Register(humago.New(mux, cfg), reader(f))
	return mux
}

func TestUsageRejectsMalformedFiltersBeforeReading(t *testing.T) {
	api := usageAPI(nil)
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"start=2026-11-01&start=2026-11-01&end=2026-02-29&byNode=true&byNode=false",
			[]string{"start:invalid_type", "end:invalid_format", "byNode:invalid_value"}},
		{"start=%ZZ&end=2026-11-01;", []string{"start:invalid_format", "end:invalid_format"}},
		{"start=&byNode=", []string{"start:invalid_format", "byNode:invalid_value"}},
	} {
		w := httptest.NewRecorder()
		api.ServeHTTP(w, httptest.NewRequest("GET", "/api/users/aaaaaaaa-abcd-4000-8000-000000000000/usage?"+tc.query, nil))
		var body struct {
			Error  string
			Issues []struct {
				Path []string
				Code string
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, issue := range body.Issues {
			if len(issue.Path) != 1 {
				t.Fatal(issue.Path)
			}
			got = append(got, issue.Path[0]+":"+issue.Code)
		}
		if w.Code != 400 || body.Error != "VALIDATION_ERROR" || !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%s: status %d, issues %v", tc.query, w.Code, got)
		}
	}
}

func TestUsagePreservesRequestIDAndExactSums(t *testing.T) {
	const id = "AAAAAAAA-ABCD-4000-8000-00000000000A"
	a, b := uuid.New(), uuid.New()
	f := &fake{row: Row{ID: uuid.MustParse(id)}, days: []metering.UsageDay{
		{Day: "2026-11-03", NodeID: a, BytesIn: math.MaxInt64, BytesOut: 1},
		{Day: "2026-11-03", NodeID: b, BytesIn: math.MaxInt64, BytesOut: math.MaxInt64},
		{Day: "2026-11-05", NodeID: b, BytesIn: 1, BytesOut: math.MaxInt64},
	}}
	api := usageAPI(f)
	for _, byNode := range []string{"false", "true"} {
		w := httptest.NewRecorder()
		api.ServeHTTP(w, httptest.NewRequest("GET", "/api/users/"+id+"/usage?start=2026-11-01&end=2026-11-08&byNode="+byNode, nil))
		var out Usage
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if w.Code != 200 || out.UserID != id || out.TotalBytesIn != "18446744073709551615" ||
			out.TotalBytesOut != "18446744073709551615" || out.Start != "2026-11-01" || out.End != "2026-11-08" {
			t.Fatalf("wrong usage envelope: %+v", out)
		}
		if byNode == "false" && (len(out.Days) != 2 || out.Days[0].BytesIn != "18446744073709551614" ||
			out.Days[0].BytesOut != "9223372036854775808" || out.Days[0].NodeID != nil || out.Days[1].Date != "2026-11-05") {
			t.Fatalf("wrong combined days: %+v", out.Days)
		}
		if byNode == "true" && (len(out.Days) != 3 || out.Days[0].NodeID == nil || *out.Days[0].NodeID != a ||
			out.Days[1].NodeID == nil || *out.Days[1].NodeID != b) {
			t.Fatalf("wrong per-node days: %+v", out.Days)
		}
	}
}
