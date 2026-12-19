package app

import (
	"encoding/json"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

func TestParseBulkItemAutoPortAndBindingReuse(t *testing.T) {
	profile := "11111111-1111-4111-8111-111111111111"
	node := "22222222-2222-4222-8222-222222222222"
	in, err := parseBulkItem([]byte(`{"profileId":"` + profile + `","nodeId":"` + node + `","remark":"bulk"}`))
	if err != nil {
		t.Fatalf("parse auto item: %v", err)
	}
	if in.Port != nil || in.ProfileID == nil || in.NodeID == nil {
		t.Fatalf("auto item=%#v", in)
	}
	binding := "33333333-3333-4333-8333-333333333333"
	reused, err := parseBulkItem([]byte(`{"bindingId":"` + binding + `","remark":"reuse"}`))
	if err != nil {
		t.Fatalf("parse binding item: %v", err)
	}
	if reused.BindingID == nil || reused.Port != nil {
		t.Fatalf("reuse item=%#v", reused)
	}
}

func TestParseBulkItemRejectsMixedBindingAndScope(t *testing.T) {
	_, err := parseBulkItem([]byte(`{"bindingId":"33333333-3333-4333-8333-333333333333","profileId":"11111111-1111-4111-8111-111111111111","nodeId":"22222222-2222-4222-8222-222222222222"}`))
	if err == nil {
		t.Fatal("accepted bindingId together with profile/node")
	}
}

func TestBulkRequestSchemasExposeContract(t *testing.T) {
	preview := bulkRequestBody(false).Content["application/json"].Schema
	if preview == nil || preview.Properties["items"] == nil || preview.Properties["portRange"] == nil {
		t.Fatal("preview schema missing bulk fields")
	}
	if preview.Properties["planHash"] != nil {
		t.Fatal("preview must not require planHash")
	}
	apply := bulkRequestBody(true).Content["application/json"].Schema
	if apply.Properties["planHash"] == nil || len(apply.Required) != 2 {
		t.Fatalf("apply schema=%#v", apply)
	}
	if *apply.Properties["items"].MaxItems != hostcreate.MaxBulkItems {
		t.Fatal("bulk item upper bound missing")
	}
}

func TestBulkAnswerDoesNotExposeInternalError(t *testing.T) {
	idx := 3
	answer := bulkAnswer(&hostcreate.BulkError{Status: 409, Code: "PORT_CONFLICT", Index: &idx, Message: "safe"})
	a, ok := answer.(*httpjson.Answer)
	if !ok || a.Status != 409 || a.Body["code"] != "PORT_CONFLICT" || a.Body["index"] != idx {
		t.Fatalf("answer=%#v", answer)
	}
	if got, _ := json.Marshal(a.Body); string(got) == "" {
		t.Fatal("answer did not serialize")
	}
}
