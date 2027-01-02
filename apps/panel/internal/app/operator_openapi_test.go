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
		OpenAPI string `json:"openapi"`
		Info    struct {
			Title string `json:"title"`
		} `json:"info"`
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(got, &doc); err != nil {
		t.Fatalf("decode generated operator OpenAPI: %v", err)
	}
	if doc.OpenAPI != "3.1.0" || doc.Info.Title != "Iceslab panel API" {
		t.Fatalf("unexpected operator OpenAPI root: version=%q title=%q", doc.OpenAPI, doc.Info.Title)
	}
	seen := make(map[string]string)
	for path, operations := range doc.Paths {
		for method, data := range operations {
			switch method {
			case "get", "post", "put", "delete", "patch":
			default:
				continue
			}
			var op struct {
				ID string `json:"operationId"`
			}
			if err := json.Unmarshal(data, &op); err != nil || op.ID == "" {
				t.Fatalf("invalid operationId on %s %s", method, path)
			}
			if prior, exists := seen[op.ID]; exists {
				t.Fatalf("duplicate operationId %s on %s and %s %s", op.ID, prior, method, path)
			}
			seen[op.ID] = method + " " + path
		}
	}
	if len(doc.Paths) < 157 || len(seen) < 211 {
		t.Fatalf("operator OpenAPI incomplete: paths=%d methods=%d", len(doc.Paths), len(seen))
	}
	for _, path := range []string{
		"/api/users/{id}", "/api/users/by-username/{username}", "/api/auth/status", "/api/auth/login", "/api/auth/logout", "/api/auth/me", "/api/auth/password", heartbeatRoute, bootstrapRoute, "/api/internal/core-files/{sha}/{token}",
	} {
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
