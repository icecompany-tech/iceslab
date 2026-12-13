package sessions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type listSnapshotStub struct {
	value any
	err   error
}

func (s listSnapshotStub) List(context.Context) (any, error) { return s.value, s.err }

func TestListSessionsHTTP(t *testing.T) {
	tests := []struct {
		name       string
		snapshot   any
		err        error
		wantStatus int
		wantBody   map[string]any
	}{
		{
			name:       "error is masked",
			err:        errors.New("database password must not escape"),
			wantStatus: http.StatusInternalServerError,
			wantBody:   map[string]any{"status": float64(500), "title": "Internal Server Error", "detail": "Internal server error"},
		},
		{
			name: "live success",
			snapshot: map[string]any{
				"rows":     []any{map[string]any{"nodeId": "node-1", "username": "alice", "engine": "xray"}},
				"coverage": []any{map[string]any{"nodeId": "node-1", "nodeName": "de-1", "state": "live", "sources": []any{"xray"}}},
			},
			wantStatus: http.StatusOK,
			wantBody: map[string]any{
				"rows":     []any{map[string]any{"nodeId": "node-1", "username": "alice", "engine": "xray"}},
				"coverage": []any{map[string]any{"nodeId": "node-1", "nodeName": "de-1", "state": "live", "sources": []any{"xray"}}},
			},
		},
		{
			name: "partial unavailable coverage",
			snapshot: map[string]any{
				"rows":     []any{map[string]any{"nodeId": "node-1", "username": "alice", "engine": "xray"}},
				"coverage": []any{map[string]any{"nodeId": "node-1", "nodeName": "de-1", "state": "partial"}, map[string]any{"nodeId": "node-2", "nodeName": "de-2", "state": "unavailable"}},
			},
			wantStatus: http.StatusOK,
			wantBody: map[string]any{
				"rows":     []any{map[string]any{"nodeId": "node-1", "username": "alice", "engine": "xray"}},
				"coverage": []any{map[string]any{"nodeId": "node-1", "nodeName": "de-1", "state": "partial"}, map[string]any{"nodeId": "node-2", "nodeName": "de-2", "state": "unavailable"}},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			api := humago.New(mux, huma.DefaultConfig("sessions-list", "test"))
			api.UseMiddleware(httpjson.ParseBody)
			Register(api, api, listSnapshotStub{value: tc.snapshot, err: tc.err}, &countingRestarter{})
			req := httptest.NewRequest(http.MethodGet, "/api/sessions", bytes.NewReader(nil))
			res := httptest.NewRecorder()
			mux.ServeHTTP(res, req)
			if res.Code != tc.wantStatus {
				t.Fatalf("status=%d want=%d body=%s", res.Code, tc.wantStatus, res.Body.String())
			}
			var got map[string]any
			if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if tc.err != nil {
				if bytes.Contains(res.Body.Bytes(), []byte(tc.err.Error())) || got["detail"] != tc.wantBody["detail"] || got["status"] != tc.wantBody["status"] {
					t.Fatal("internal error exposed or public response changed")
				}
				return
			}
			if !reflect.DeepEqual(got, tc.wantBody) {
				t.Fatalf("body=%#v want %#v", got, tc.wantBody)
			}
		})
	}
}
