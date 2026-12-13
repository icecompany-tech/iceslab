package parity_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestNativeProfileTestConnect(t *testing.T) {
	withNativeOperator(t, func(f nativeOperator) {
		assertNativeProfileTestConnect(t, f)
	})
}

// assertNativeProfileTestConnect exercises the API-stand authorization envelope
// for test-connect. It deliberately uses a missing profile, so the operator
// path reaches the real writer boundary without opening any probe connection.
// The caller owns the stand and the isolated database.
func assertNativeProfileTestConnect(t *testing.T, f nativeOperator) {
	t.Helper()
	id := uuid.NewString()
	path := "/api/profiles/" + id + "/test-connect"

	if status, _ := f.call(http.MethodPost, path, "", "{}"); status != http.StatusUnauthorized {
		t.Fatalf("missing profile test-connect auth status=%d, want 401", status)
	}

	readToken := f.token(`["profiles:read"]`, nil)
	if status, _ := f.call(http.MethodPost, path, readToken, "{}"); status != http.StatusForbidden {
		t.Fatalf("read-only profile test-connect status=%d, want 403", status)
	}
	restrictedToken := f.token(`["profiles:write"]`, `["GET /api/profiles/:id"]`)
	if status, _ := f.call(http.MethodPost, path, restrictedToken, "{}"); status != http.StatusForbidden {
		t.Fatalf("operation-restricted profile test-connect status=%d, want 403", status)
	}

	operatorToken := f.token(`["profiles:write"]`, nil)
	status, body := f.call(http.MethodPost, path, operatorToken, "{}")
	if status != http.StatusNotFound {
		t.Fatalf("operator missing profile test-connect status=%d, want 404", status)
	}
	if body == nil || body["error"] != "NOT_FOUND" {
		t.Fatal("missing profile test-connect did not return NOT_FOUND")
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal("marshal profile test-connect error")
	}
	if strings.Contains(string(encoded), id) || strings.Contains(string(encoded), operatorToken) {
		t.Fatal("profile test-connect error reflected identifier or token")
	}
}
