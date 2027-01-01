package coreinstall

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

func TestCoreInstallCreateHTTPConflict(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{ErrInstallIDConflict, "INSTALL_ID_CONFLICT"},
		{ErrInstallBusy, "NODE_INSTALL_BUSY"},
	} {
		mux := http.NewServeMux()
		api := humago.New(mux, huma.DefaultConfig("coreinstall", "test"))
		api.UseMiddleware(httpjson.ParseBody)
		RegisterCreate(api, func(context.Context, uuid.UUID, BinaryRequest, kernel.Principal) (Record, error) {
			return Record{}, fmt.Errorf("fixture detail: %w", tc.err)
		})
		res := postCoreInstall(mux, uuid.New(), uuid.New(), true)
		var body map[string]any
		if res.Code != http.StatusConflict || json.Unmarshal(res.Body.Bytes(), &body) != nil || body["error"] != tc.code ||
			strings.Contains(res.Body.String(), "fixture detail") {
			t.Errorf("expected HTTP 409 with %s, got HTTP %d", tc.code, res.Code)
		}
	}
}

func TestCoreInstallCreateHTTPCurrentOperation(t *testing.T) {
	operationID := uuid.NewString()
	reachable, version, tools := true, "1.2.3", "2.3.4"
	updated := time.Date(2026, 12, 30, 9, 8, 7, 0, time.UTC)
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("coreinstall", "test"))
	api.UseMiddleware(httpjson.ParseBody)
	calls := 0
	RegisterCreate(api, func(_ context.Context, _ uuid.UUID, req BinaryRequest, _ kernel.Principal) (Record, error) {
		calls++
		return Record{
			Operation: Operation{ID: operationID, Engine: req.Engine, Status: Succeeded, Accepted: true},
			Intent:    json.RawMessage(`{"engine":"xray","release":"stored","status":"queued","ticket":"fixture-detail"}`),
			Ticket:    "fixture-ticket", NodeAddress: "fixture-address",
			CurrentReachable: &reachable, CurrentVersion: &version, CurrentToolsVersion: &tools,
			CreatedAt: updated.Add(-time.Second), UpdatedAt: updated,
		}, nil
	})
	nodeID, reqID := uuid.New(), uuid.New()
	if res := postCoreInstall(mux, nodeID, reqID, false); res.Code != http.StatusUnauthorized || calls != 0 {
		t.Fatalf("anonymous request status=%d create calls=%d", res.Code, calls)
	}
	res := postCoreInstall(mux, nodeID, reqID, true)
	var body struct {
		Operation map[string]any `json:"operation"`
	}
	if res.Code != http.StatusAccepted || json.Unmarshal(res.Body.Bytes(), &body) != nil || calls != 1 {
		t.Fatalf("authorized request status=%d create calls=%d", res.Code, calls)
	}
	want := map[string]any{
		"id": operationID, "engine": "xray", "release": "stored", "status": Succeeded,
		"confirmedByAgent": true, "agentReachable": true, "version": version, "toolsVersion": tools,
		"code": nil, "createdAt": updated.Add(-time.Second).Format(time.RFC3339),
		"updatedAt": updated.Format(time.RFC3339),
	}
	if len(body.Operation) != len(want) || strings.Contains(res.Body.String(), "fixture-") {
		t.Fatal("unexpected public operation fields")
	}
	for key, value := range want {
		if got, present := body.Operation[key]; !present || got != value {
			t.Errorf("unexpected public field %q", key)
		}
	}
}

func postCoreInstall(handler http.Handler, nodeID, requestID uuid.UUID, authenticated bool) *httptest.ResponseRecorder {
	body := `{"engine":"xray","release":"1.2.3","requestId":"` + requestID.String() + `","confirmed":true}`
	req := httptest.NewRequest(http.MethodPost, "/api/nodes/"+nodeID.String()+"/core-installations", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if authenticated {
		req = req.WithContext(kernel.WithPrincipal(req.Context(), kernel.Principal{AdminID: uuid.NewString()}))
	}
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	return res
}
