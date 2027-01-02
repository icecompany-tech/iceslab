package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
)

const (
	sharedPoolTestOrigin  = "https://fixture.invalid"
	sharedPoolTestProduct = "d0f46715-c137-40ce-b43c-08e945b83a71"
	sharedPoolTestUser    = "1188b465-75e8-4d5a-9a36-c21b10d933af"
	sharedPoolTestSquad   = "ea190d32-6250-4ba8-9aad-5348e2fe7d2a"
	sharedPoolTestAddress = "f2704fe8-d6b1-42c4-883a-ba032cf55c2c"
	sharedPoolTestPath    = "/api/product-access/products/" + sharedPoolTestProduct + "/shared-pool"
)

func TestSharedPoolStrictRequests(t *testing.T) {
	candidate := `{"addressId":"` + sharedPoolTestAddress + `","weight":7}`
	configure := `{"action":"configure","expectedRevision":0,"softLimit":50,"hardLimit":100,"candidates":[` + candidate + `]}`
	assign := `{"action":"assign","expectedRevision":1,"userId":"` + sharedPoolTestUser + `","squadId":"` + sharedPoolTestSquad + `"}`
	revoke := `{"action":"revoke","expectedRevision":9007199254740993,"userId":"` + sharedPoolTestUser + `"}`

	for _, tc := range []struct {
		name, body string
	}{
		{"create with defaults", configure},
		{"paired overrides", strings.Replace(configure, candidate, strings.TrimSuffix(candidate, "}")+`,"softLimit":5,"hardLimit":10}`, 1)},
		{"existing catalog may be empty", strings.Replace(strings.Replace(configure, "Revision\":0", "Revision\":1", 1), candidate, "", 1)},
		{"assign", assign},
		{"revoke with int64 revision", revoke},
	} {
		t.Run(tc.name, func(t *testing.T) {
			change, ok := parseSharedPoolChange([]byte(tc.body))
			if !ok {
				t.Fatal("valid request was rejected")
			}
			if tc.name == "create with defaults" && (len(change.Candidates) != 1 || change.Candidates[0].SoftLimit != 0 || change.Candidates[0].HardLimit != 0) {
				t.Fatal("omitted overrides must remain zero internally")
			}
			if tc.name == "revoke with int64 revision" && change.ExpectedRevision != 9007199254740993 {
				t.Fatal("revision lost integer precision")
			}
		})
	}

	for name, body := range map[string]string{
		"null": "null", "array": "[]", "trailing": configure + "{}",
		"unknown key":          strings.Replace(configure, `"softLimit":50`, `"softLimit":50,"poolId":"marker"`, 1),
		"case alias":           strings.Replace(configure, "expectedRevision", "ExpectedRevision", 1),
		"escaped duplicate":    strings.Replace(assign, `"action":"assign"`, `"action":"assign","acti\u006fn":"assign"`, 1),
		"null candidate":       strings.Replace(configure, candidate, "null", 1),
		"null candidates":      strings.Replace(configure, "["+candidate+"]", "null", 1),
		"duplicate addresses":  strings.Replace(configure, candidate, candidate+","+candidate, 1),
		"nested duplicate":     strings.Replace(configure, `"weight":7`, `"weight":7,"weight":8`, 1),
		"nested unknown":       strings.Replace(configure, `"weight":7`, `"weight":7,"ip":"marker"`, 1),
		"one override":         strings.Replace(configure, `"weight":7`, `"weight":7,"softLimit":5`, 1),
		"reverse override":     strings.Replace(configure, `"weight":7`, `"weight":7,"softLimit":9,"hardLimit":5`, 1),
		"null override":        strings.Replace(configure, `"weight":7`, `"weight":7,"softLimit":null,"hardLimit":5`, 1),
		"fractional weight":    strings.Replace(configure, `"weight":7`, `"weight":7.0`, 1),
		"large weight":         strings.Replace(configure, `"weight":7`, `"weight":1001`, 1),
		"large limit":          strings.Replace(configure, `"hardLimit":100`, `"hardLimit":1000001`, 1),
		"zero limit":           strings.Replace(configure, `"softLimit":50`, `"softLimit":0`, 1),
		"reverse limits":       strings.Replace(configure, `"hardLimit":100`, `"hardLimit":49`, 1),
		"empty creation":       strings.Replace(configure, candidate, "", 1),
		"zero assign revision": strings.Replace(assign, `"expectedRevision":1`, `"expectedRevision":0`, 1),
		"missing squad":        strings.Replace(assign, `,"squadId":"`+sharedPoolTestSquad+`"`, "", 1),
		"revoke with squad":    strings.Replace(revoke, "}", `,"squadId":"`+sharedPoolTestSquad+`"}`, 1),
		"noncanonical user":    strings.Replace(assign, sharedPoolTestUser, strings.ToUpper(sharedPoolTestUser), 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, ok := parseSharedPoolChange([]byte(body)); ok {
				t.Fatal("invalid request was accepted")
			}
		})
	}
}

func TestSharedPoolAdminSessionAndOrigin(t *testing.T) {
	admin := kernel.Principal{AdminID: sharedPoolTestProduct, Role: "admin"}
	operator := admin
	operator.Role = "operator"
	token := admin
	token.Token = &kernel.TokenGrant{Scopes: []string{"*"}}
	for _, tc := range []struct {
		name, method, path, body string
		principal                kernel.Principal
		customize                func(*http.Request)
		want                     int
	}{
		{"API token GET", "GET", sharedPoolTestPath, "", token, nil, 403},
		{"API token PUT", "PUT", sharedPoolTestPath, "{}", token, nil, 403},
		{"operator", "GET", sharedPoolTestPath, "", operator, nil, 403},
		{"no cookie", "GET", sharedPoolTestPath, "", admin, func(r *http.Request) { r.Header.Del("Cookie") }, 403},
		{"bearer and cookie", "GET", sharedPoolTestPath, "", admin, func(r *http.Request) { r.Header.Set("Authorization", "Bearer fixture") }, 403},
		{"foreign origin", "PUT", sharedPoolTestPath, "{}", admin, func(r *http.Request) { r.Header.Set("Origin", "https://other.invalid") }, 403},
		{"no origin", "PUT", sharedPoolTestPath, "{}", admin, func(r *http.Request) { r.Header.Del("Origin") }, 403},
		{"duplicate origin", "PUT", sharedPoolTestPath, "{}", admin, func(r *http.Request) { r.Header.Add("Origin", sharedPoolTestOrigin) }, 403},
		{"wrong media", "PUT", sharedPoolTestPath, "{}", admin, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 415},
		{"encoded body", "PUT", sharedPoolTestPath, "{}", admin, func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") }, 415},
		{"invalid ID", "GET", strings.Replace(sharedPoolTestPath, sharedPoolTestProduct, "bad-id", 1), "", admin, nil, 400},
		{"invalid body", "PUT", sharedPoolTestPath, "{}", admin, nil, 400},
		{"oversized body", "PUT", sharedPoolTestPath, strings.Repeat(" ", httpjson.BodyLimit+1), admin, nil, 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			api := humago.New(mux, apiConfig("test"))
			registerSharedPoolRoutes(api, Parts{Auth: releaseAccessVerifier{p: tc.principal}}, sharedPoolTestOrigin,
				func(context.Context, uuid.UUID, *sharedPoolChange) (sharedPoolView, error) {
					t.Fatal("unauthorized or malformed request reached backend")
					return sharedPoolView{}, nil
				})
			req := sharedPoolTestRequest(tc.method, tc.path, tc.body)
			if tc.customize != nil {
				tc.customize(req)
			}
			reply := httptest.NewRecorder()
			mux.ServeHTTP(reply, req)
			if reply.Code != tc.want || reply.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatalf("status=%d cache=%q, want %d and no-store", reply.Code, reply.Header().Get("Cache-Control"), tc.want)
			}
		})
	}
}

func TestSharedPoolSuccessAndErrorContract(t *testing.T) {
	admin := kernel.Principal{AdminID: sharedPoolTestProduct, Role: "admin"}
	mux := http.NewServeMux()
	api := humago.New(mux, apiConfig("test"))
	var calls int
	var backendErr error
	registerSharedPoolRoutes(api, Parts{Auth: releaseAccessVerifier{p: admin}}, sharedPoolTestOrigin,
		func(_ context.Context, id uuid.UUID, change *sharedPoolChange) (sharedPoolView, error) {
			calls++
			if id.String() != sharedPoolTestProduct {
				t.Fatal("backend received incorrect product")
			}
			if backendErr != nil {
				return sharedPoolView{}, fmt.Errorf("fixture-private: %w", backendErr)
			}
			view := sharedPoolView{ProductID: id.String(), NodeID: sharedPoolTestSquad}
			if change == nil {
				return view, nil
			}
			if change.Action != "assign" || change.ExpectedRevision != 1 || change.UserID != sharedPoolTestUser || change.SquadID != sharedPoolTestSquad {
				t.Fatal("backend received incorrect change")
			}
			view.Revision = 2
			view.Candidates = []sharedPoolCandidateView{{AddressID: sharedPoolTestAddress, Weight: 1, SoftLimit: 50, HardLimit: 100, Healthy: true, Confirmed: true, Assigned: 1}}
			view.Assignments = []sharedPoolAssignmentView{{UserID: sharedPoolTestUser, SquadID: sharedPoolTestSquad, AddressID: sharedPoolTestAddress}}
			return view, nil
		})

	call := func(method, body string) *httptest.ResponseRecorder {
		t.Helper()
		reply := httptest.NewRecorder()
		mux.ServeHTTP(reply, sharedPoolTestRequest(method, sharedPoolTestPath, body))
		return reply
	}
	body := `{"action":"assign","expectedRevision":1,"userId":"` + sharedPoolTestUser + `","squadId":"` + sharedPoolTestSquad + `"}`
	for _, tc := range []struct{ method, body, want string }{
		{http.MethodGet, "", `{"productId":"` + sharedPoolTestProduct + `","nodeId":"` + sharedPoolTestSquad + `","revision":0,"candidates":[],"assignments":[]}`},
		{http.MethodPut, body, `{"productId":"` + sharedPoolTestProduct + `","nodeId":"` + sharedPoolTestSquad + `","revision":2,"candidates":[{"addressId":"` + sharedPoolTestAddress + `","weight":1,"softLimit":50,"hardLimit":100,"healthy":true,"confirmed":true,"assigned":1}],"assignments":[{"userId":"` + sharedPoolTestUser + `","squadId":"` + sharedPoolTestSquad + `","addressId":"` + sharedPoolTestAddress + `"}]}`},
	} {
		reply := call(tc.method, tc.body)
		if reply.Code != 200 || strings.TrimSpace(reply.Body.String()) != tc.want {
			t.Fatalf("invalid %s response: %d %q", tc.method, reply.Code, reply.Body.String())
		}
	}
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{exitrights.ErrInvalidRequest, 400, "INVALID_SHARED_POOL"},
		{exitrights.ErrNoAccess, 403, "FORBIDDEN"},
		{exitrights.ErrConflict, 409, "SHARED_POOL_CHANGED"},
		{exitrights.ErrUnavailable, 409, "SHARED_POOL_UNAVAILABLE"},
		{exitrights.ErrLeaseConflict, 409, "SHARED_POOL_UNAVAILABLE"},
		{exitrights.ErrCapacity, 409, "SHARED_POOL_UNAVAILABLE"},
		{exitrights.ErrUnconfirmed, 409, "SHARED_POOL_UNAVAILABLE"},
		{errors.New("fixture-private"), 500, "INTERNAL_ERROR"},
	} {
		backendErr = tc.err
		reply := call(http.MethodPut, body)
		var doc map[string]any
		if reply.Code != tc.status || json.Unmarshal(reply.Body.Bytes(), &doc) != nil || doc["error"] != tc.code ||
			strings.Contains(reply.Body.String(), "fixture-private") {
			t.Fatalf("invalid mapped response: %d %q", reply.Code, reply.Body.String())
		}
	}
	if calls != 10 {
		t.Fatalf("backend calls: %d", calls)
	}
	path := api.OpenAPI().Paths[sharedPoolPath]
	if path == nil || path.Get == nil || path.Put == nil ||
		len(path.Put.RequestBody.Content["application/json"].Schema.OneOf) != 3 {
		t.Fatal("missing shared pool operation or request variants")
	}
}

func TestSharedPoolOperatorOpenAPI(t *testing.T) {
	const path = "/api/product-access/products/{id}/shared-pool"
	spec, err := OperatorOpenAPI("test")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			OperationID string `json:"operationId"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(spec, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Paths[path]["get"].OperationID != "getProductSharedPool" ||
		doc.Paths[path]["put"].OperationID != "putProductSharedPool" ||
		doc.Paths["/api/product-access/products/{id}"]["put"].OperationID != "putProductAccessProduct" {
		t.Fatal("operator OpenAPI must register both the product and shared pool operations")
	}
}

func sharedPoolTestRequest(method, path, body string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Origin", sharedPoolTestOrigin)
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(&http.Cookie{Name: "iceslab_auth", Value: "fixture"})
	return r
}
