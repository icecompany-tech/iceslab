package httpjson_test

import (
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

func TestISOIsToISOString(t *testing.T) {
	at := time.Date(2026, time.November, 7, 3, 4, 5, 678_999_000, time.FixedZone("msk", 3*60*60))
	// Cut, not rounded, and in UTC: a JS Date holds milliseconds.
	if got := httpjson.ISO(at); got != "2026-11-07T00:04:05.678Z" {
		t.Errorf("got %s", got)
	}
	if got := httpjson.ISO(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)); got != "2026-01-01T00:00:00.000Z" {
		t.Errorf("three digits even when zero: got %s", got)
	}
}

func TestUUIDRules(t *testing.T) {
	const all = "00000000-0000-0000-0000-000000000001" // the seeded All squad
	if _, refusal := httpjson.ParseUUID("id", all); refusal == nil {
		t.Error("z.uuid() refuses a version digit of 0")
	}
	if _, refusal := httpjson.ParsePermissiveUUID("id", all); refusal != nil {
		t.Error("PermissiveUuid takes it")
	}
	for _, bad := range []string{"not-a-uuid", "", all + "\n"} {
		if _, refusal := httpjson.ParsePermissiveUUID("id", bad); refusal == nil || refusal.Code != httpjson.CodeInvalidInput {
			t.Errorf("%q: want a refusal of invalid input", bad)
		}
	}
	id, refusal := httpjson.ParseUUID("id", "00000000-0000-4000-8000-00000000000A")
	if refusal != nil || id.String() != "00000000-0000-4000-8000-00000000000a" {
		t.Errorf("upper case hex is taken and answered lower: %v %v", id, refusal)
	}
}

func TestARefusalAnswersInTheOldShape(t *testing.T) {
	r := &kernel.Refusal{Code: "NOT_FOUND", Message: "Squad x not found", Fields: map[string]any{"field": "name"}}
	blob, err := httpjson.Refused(404, r).MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	if got := string(blob); got != `{"error":"NOT_FOUND","field":"name","message":"Squad x not found"}` {
		t.Errorf("got %s", got)
	}
}
