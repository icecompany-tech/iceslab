package parity_test

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"testing"

	"github.com/google/uuid"
)

func TestE4TokenRightsPostgres(t *testing.T) {
	withProductAccessOperator(t, func(f productAccessOperator) {
		f.login(t)
		const collection = "/api/api-tokens"
		path := "/api/regions"
		prefix := "a2-" + uuid.NewString()[:8]

		for _, tc := range []struct {
			name   string
			rights map[string]any
		}{
			{"omitted_scopes", nil},
			{"empty_scopes", map[string]any{"scopes": []string{}}},
			{"selection_without_scopes", map[string]any{"operations": []string{"GET /api/regions"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				in := map[string]any{"name": prefix + "-" + tc.name}
				for key, value := range tc.rights {
					in[key] = value
				}
				before := readTokenIssueEffects(t, f)
				status, body := f.request(t, true, http.MethodPost, collection, in, f.origin)
				_, hasToken := body["token"]
				if status != http.StatusBadRequest || body["error"] != "VALIDATION_ERROR" || hasToken {
					t.Errorf("invalid token issuance: HTTP %d, want 400 VALIDATION_ERROR and no credential", status)
				}
				if after := readTokenIssueEffects(t, f); after != before {
					t.Error("invalid issuance changed the token rows or issuance audit")
				}
			})
		}

		issue := func(t *testing.T, name string, scopes []string, operations any) string {
			t.Helper()
			status, body := f.request(t, true, http.MethodPost, collection, map[string]any{
				"name": prefix + "-" + name, "scopes": scopes, "operations": operations,
			}, f.origin)
			token := mapString(body, "token")
			if status != http.StatusCreated || token == "" {
				t.Fatalf("issue %s token: HTTP %d, want 201 with a credential", name, status)
			}
			return token
		}
		assertCall := func(t *testing.T, token, method, route string, want int, wantCode string) {
			t.Helper()
			status, body := f.request(t, false, method, route, nil, f.origin, token)
			if status != want || (wantCode != "" && body["error"] != wantCode) {
				t.Errorf("%s %s: HTTP %d, want %d (%s)", method, route, status, want, wantCode)
			}
		}

		t.Run("limited", func(t *testing.T) {
			token := issue(t, "limited", []string{"regions:read"}, []string{"GET /api/regions"})
			assertCall(t, token, http.MethodGet, path, http.StatusOK, "")
			assertCall(t, token, http.MethodGet, "/api/nodes", http.StatusForbidden, "FORBIDDEN")

			wildcard := issue(t, "limited-wildcard", []string{"*"}, []string{"GET /api/regions"})
			assertCall(t, wildcard, http.MethodGet, path, http.StatusOK, "")
			assertCall(t, wildcard, http.MethodGet, "/api/nodes", http.StatusForbidden, "FORBIDDEN")

			wrongScope := issue(t, "wrong-scope", []string{"nodes:read"}, []string{"GET /api/regions"})
			assertCall(t, wrongScope, http.MethodGet, path, http.StatusForbidden, "FORBIDDEN")

			scopesOnly := issue(t, "scopes-only", []string{"regions:read"}, nil)
			assertCall(t, scopesOnly, http.MethodGet, path, http.StatusOK, "")
			assertCall(t, scopesOnly, http.MethodGet, "/api/nodes", http.StatusForbidden, "FORBIDDEN")
		})
		t.Run("empty_operations", func(t *testing.T) {
			token := issue(t, "empty-operations", []string{"regions:read"}, []string{})
			assertCall(t, token, http.MethodGet, path, http.StatusForbidden, "FORBIDDEN")
		})
		t.Run("full_and_legacy", func(t *testing.T) {
			explicit := issue(t, "full", []string{"*"}, nil)
			legacy := "icp_" + uuid.NewString()
			digest := sha256.Sum256([]byte(legacy))
			if _, err := f.pool.Exec(f.ctx, `INSERT INTO api_tokens(id,name,token_hash,scopes,operations,created_by_admin_id)
				VALUES($1,$2,$3,'[]'::jsonb,NULL,$4)`, uuid.New(), prefix+"-legacy", hex.EncodeToString(digest[:]), f.admin); err != nil {
				t.Fatal("could not seed the synthetic legacy token")
			}
			for _, tc := range []struct {
				name, token string
			}{{"explicit", explicit}, {"legacy", legacy}} {
				t.Run(tc.name, func(t *testing.T) {
					assertCall(t, tc.token, http.MethodGet, path, http.StatusOK, "")
					assertCall(t, tc.token, http.MethodGet, "/api/nodes", http.StatusOK, "")
					assertCall(t, tc.token, http.MethodGet, collection, http.StatusForbidden, "FORBIDDEN")
					assertCall(t, tc.token, http.MethodGet, collection+"/operations", http.StatusForbidden, "FORBIDDEN")
				})
			}
		})
	})
}

type tokenIssueEffects struct {
	rows, audit int64
}

func readTokenIssueEffects(t *testing.T, f productAccessOperator) tokenIssueEffects {
	t.Helper()
	var effects tokenIssueEffects
	if err := f.pool.QueryRow(f.ctx, `SELECT
		(SELECT count(*) FROM api_tokens WHERE created_by_admin_id=$1),
		(SELECT count(*) FROM admin_audit_events WHERE actor_id=$1 AND action='apiToken.create')`,
		f.admin).Scan(&effects.rows, &effects.audit); err != nil {
		t.Fatal("could not read token issuance effects")
	}
	return effects
}
