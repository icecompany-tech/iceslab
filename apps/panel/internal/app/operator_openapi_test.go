package app

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"testing"
)

func TestOperatorOpenAPIIsCommitted(t *testing.T) {
	const path = "../../api/operator-openapi.json"
	got, err := OperatorOpenAPI("dev")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(got, &doc); err != nil {
		t.Fatalf("decode generated operator OpenAPI: %v", err)
	}
	if len(doc.Paths) < 157 {
		t.Fatalf("operator OpenAPI unexpectedly incomplete: %d paths", len(doc.Paths))
	}
	for _, path := range []string{"/api/users/{id}", "/api/users/by-username/{username}", "/api/auth/password", heartbeatRoute, bootstrapRoute} {
		if _, ok := doc.Paths[path]; !ok {
			t.Fatalf("operator OpenAPI is missing %s", path)
		}
	}
	var password struct {
		RequestBody struct {
			Content map[string]struct {
				Schema struct {
					Properties map[string]struct {
						Pattern   string
						WriteOnly bool
					}
					Required []string
				}
			}
		}
	}
	if err := json.Unmarshal(doc.Paths["/api/auth/password"]["put"], &password); err != nil {
		t.Fatal(err)
	}
	schema := password.RequestBody.Content["application/json"].Schema
	code := schema.Properties["totpCode"]
	if code.Pattern != "^[0-9]{6}$" || !code.WriteOnly || slices.Contains(schema.Required, "totpCode") {
		t.Fatal("password changes must document the optional six-digit TOTP code")
	}
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("operator OpenAPI differs from committed api/operator-openapi.json; run UPDATE_GOLDEN=1")
	}
}
