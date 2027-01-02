package cascades

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
	"github.com/jackc/pgx/v5/pgconn"
)

type dedicatedConflictWriter struct {
	err error
}

func (w dedicatedConflictWriter) CreateAndRead(context.Context, input.Create) (Cascade, error) {
	return Cascade{}, w.err
}

func (w dedicatedConflictWriter) UpdateFields(context.Context, uuid.UUID, input.Update) error {
	return w.err
}

func TestCascadeDedicatedNodeConflictHTTP(t *testing.T) {
	const constraint = "dedicated_node_cascade_conflict"
	const post = `{"name":"test","positions":[{"position":0,"nodeIds":["11111111-1111-4111-8111-111111111111"],"entryProtocol":"xray","linkProtocol":"vless"}],"directions":[{"nodeIds":["22222222-2222-4222-8222-222222222222"]}]}`
	const put = `{"enabled":true}`
	id := uuid.New()
	for _, route := range []struct {
		method, path, body, table string
	}{
		{http.MethodPost, "/api/cascades", post, "cascade_position_nodes"},
		{http.MethodPut, "/api/cascades/" + id.String(), put, "cascades"},
	} {
		for _, tc := range []struct {
			name, sqlstate, constraint string
			wrapped                    bool
			status                     int
		}{
			{"exact", "23505", constraint, false, http.StatusConflict},
			{"wrapped", "23505", constraint, true, http.StatusConflict},
			{"other unique violation", "23505", "another_unique_key", true, http.StatusInternalServerError},
			{"serialization failure", "40001", constraint, true, http.StatusInternalServerError},
		} {
			t.Run(route.method+"/"+tc.name, func(t *testing.T) {
				var failure error = &pgconn.PgError{
					Code: tc.sqlstate, ConstraintName: tc.constraint, TableName: route.table,
					Message: "private fixture message", Detail: "private fixture detail",
				}
				if tc.wrapped {
					failure = fmt.Errorf("cascade transaction: %w", fmt.Errorf("write cascade: %w", failure))
				}
				mux := http.NewServeMux()
				cfg := huma.DefaultConfig("cascade", "test")
				cfg.CreateHooks = nil
				api := humago.New(mux, cfg)
				group := huma.NewGroup(api)
				group.UseMiddleware(httpjson.ParseBody)
				writer := dedicatedConflictWriter{err: failure}
				RegisterCreate(group, writer, func(context.Context, string, *Cascade, error) {})
				RegisterUpdate(group, writer, nil)

				req := httptest.NewRequest(route.method, route.path, strings.NewReader(route.body))
				req.Header.Set("Content-Type", "application/json")
				res := httptest.NewRecorder()
				mux.ServeHTTP(res, req)
				if res.Code != tc.status {
					t.Fatalf("HTTP %d, want %d", res.Code, tc.status)
				}
				if tc.status != http.StatusConflict {
					if strings.Contains(res.Body.String(), "DEDICATED_NODE_CONFLICT") {
						t.Fatal("unrelated database error was mapped to a dedicated node conflict")
					}
					return
				}
				var body map[string]string
				if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil ||
					len(body) != 2 || body["error"] != "DEDICATED_NODE_CONFLICT" ||
					body["message"] != "A dedicated node cannot be used in a cascade." {
					t.Fatal("unexpected dedicated node conflict response")
				}
			})
		}
	}
}
