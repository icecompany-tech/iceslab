package app

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestDedicatedAssignmentLeaseCAS(t *testing.T) {
	const id = "c0ffeeab-1973-4501-837b-000000000001"
	const prefix = `{"action":"revoke","expectedVersion":2`
	parse := func(suffix string) (productAccessChange, bool) {
		return parseDedicatedAssignment(&productAccessInput{ID: id, RawBody: []byte(prefix + suffix + "}")})
	}
	for _, invalid := range []string{"", `,"expectedLeaseVersion":0`, `,"expectedLeaseVersion":null`, `,"expectedLeaseVersion":-1`, `,"expectedLeaseVersion":1.2`, `,"expectedLeaseVersion":9007199254740991`, `,"expectedLeaseVersion":1,"expectedLeaseVersion":2`, `,"ExpectedLeaseVersion":3`, `,"expectedLeaseVersion":5,"userId":"extra"`} {
		if _, ok := parse(invalid); ok {
			t.Error("revoke accepted missing, ambiguous or invalid lease version")
		}
	}
	if c, ok := parse(`,"expectedLeaseVersion":5`); !ok || c.expected != 2 || c.dedicated == nil || c.dedicated.leaseVersion != 5 || !c.dedicated.revoke {
		t.Fatal("revoke rejected independent lease and assignment revisions")
	}
}

func TestDedicatedAssignmentContract(t *testing.T) {
	raw, err := OperatorOpenAPI("test")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			OperationID string                `json:"operationId"`
			Security    []map[string][]string `json:"security"`
			RequestBody struct {
				Content map[string]struct {
					Schema struct {
						OneOf []struct {
							Required             []string
							AdditionalProperties bool
						} `json:"oneOf"`
					}
				} `json:"content"`
			} `json:"requestBody"`
		} `json:"paths"`
	}
	if err = json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	ops := doc.Paths["/api/product-access/assignments/{id}/dedicated-node"]
	if len(ops) != 2 {
		t.Fatal("missing dedicated assignment methods")
	}
	for method, id := range map[string]string{"get": "getDedicatedAssignment", "put": "putDedicatedAssignment"} {
		op := ops[method]
		if op.OperationID != id || len(op.Security) != 1 || len(op.Security[0]) != 1 || op.Security[0]["OperatorCookie"] == nil {
			t.Errorf("dedicated %s must be cookie-only", strings.ToUpper(method))
		}
	}
	bodies := ops["put"].RequestBody.Content["application/json"].Schema.OneOf
	if len(bodies) != 2 || len(bodies[0].Required) != 6 || len(bodies[1].Required) != 3 || !slices.Contains(bodies[1].Required, "expectedLeaseVersion") || bodies[0].AdditionalProperties || bodies[1].AdditionalProperties {
		t.Fatal("dedicated reserve and revoke must be distinct closed shapes")
	}
}
