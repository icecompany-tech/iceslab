package httpjson_test

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

func query(raw string) httpjson.Query {
	req := httptest.NewRequest("GET", "/?"+raw, nil)
	var q httpjson.Query
	q.Resolve(humago.NewContext(nil, req, httptest.NewRecorder()))
	return q
}

// Word for word what zod 4 answers for z.enum(["default","tls","none"]), taken from
// the old backend's own zod on 2026-11-10.
func TestAnEnumRefusesAsZod(t *testing.T) {
	q := query("securityLayer=x")
	_, r := q.OptionalEnum("securityLayer", []string{"default", "tls", "none"})
	if r == nil {
		t.Fatal("x was taken")
	}
	got, err := json.Marshal(r.Fields["issues"])
	if err != nil {
		t.Fatal(err)
	}
	const want = `[{"code":"invalid_value","message":"Invalid option: expected one of \"default\"|\"tls\"|\"none\"","path":["securityLayer"],"values":["default","tls","none"]}]`
	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	for _, raw := range []string{"securityLayer", "securityLayer=", "securityLayer=tls&securityLayer=tls", "securityLayer=tls;", "securityLayer=%XX"} {
		q := query(raw)
		if v, refusal := q.OptionalEnum("securityLayer", []string{"tls"}); refusal == nil || v != nil {
			t.Errorf("%s: expected validation refusal", raw)
		}
	}
	q = query("another=value")
	if v, refusal := q.OptionalEnum("securityLayer", []string{"tls"}); v != nil || refusal != nil {
		t.Fatal("absent parameter should be optional")
	}
	q = query("securityLayer=%74ls")
	if v, refusal := q.OptionalEnum("securityLayer", []string{"tls"}); v == nil || *v != "tls" || refusal != nil {
		t.Fatal("encoded choice rejected")
	}
}
