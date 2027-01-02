package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

func TestProductAccessSessionAndStrictBody(t *testing.T) {
	const origin = "https://fixture.invalid"
	const id = "d0f46715-c137-40ce-b43c-08e945b83a71"
	const product = "/api/product-access/products/" + id
	const assignment = "/api/product-access/assignments/" + id
	const dedicated = assignment + "/dedicated-node"
	admin := kernel.Principal{AdminID: id, AdminLabel: "fixture", Role: "admin"}
	token := admin
	token.Token = &kernel.TokenGrant{Scopes: []string{"*"}}
	for _, tc := range []struct {
		name, path, body string
		status           int
	}{
		{"token", "/api/product-access", "", 403},
		{"token availability", "/api/product-access/availability", "", 403},
		{"token write", product, "{}", 403},
		{"token dedicated", dedicated, "{}", 403},
		{"token dedicated get", dedicated, "", 403},
		{"dedicated extra", dedicated, `{"action":"revoke","expectedVersion":1,"userId":"fixture-marker"}`, 400},
		{"dedicated invalid", dedicated, `{"action":"reserve","expectedVersion":1,"expectedProductVersion":1,"nodeId":"` + id + `","ttlSeconds":0,"quarantineSeconds":60}`, 400},
		{"dedicated duplicate", dedicated, `{"action":"revoke","expectedVersion":2,"expectedVersion":1}`, 400},
		{"operator", assignment, "{}", 403},
		{"missing cookie", "/api/product-access", "", 403},
		{"bearer and cookie", product, "{}", 403},
		{"cross origin", product, "{}", 403},
		{"duplicate origin", assignment, "{}", 403},
		{"missing origin", product, "{}", 403},
		{"wrong media", product, "{}", 415},
		{"malformed ID", "/api/product-access/products/invalid", `{"expectedVersion":0,"bindingIds":[]}`, 400},
		{"duplicate", product, `{"expectedVersion":1,"expectedVersion":0,"bindingIds":[]}`, 400},
		{"null", product, `{"expectedVersion":null,"bindingIds":[]}`, 400},
		{"unsupported", assignment, `{"expectedVersion":0,"userId":"` + id + `","productId":"` + id + `","denied":false,"revoked":false,"leaseId":"fixture-marker"}`, 400},
		{"trailing", product, `{"expectedVersion":1,"bindingIds":[]}{}`, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			api := humago.New(mux, apiConfig("test"))
			principal := admin
			if strings.HasPrefix(tc.name, "token") {
				principal = token
			}
			if tc.name == "operator" {
				principal.Role = "operator"
			}
			registerProductAccess(api, Parts{Auth: releaseAccessVerifier{p: principal}}, nil, nil, origin, kernel.SystemClock{})
			method := http.MethodPut
			if tc.body == "" {
				method = http.MethodGet
			}
			req := httptest.NewRequest(method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Origin", origin)
			req.Header.Set("Content-Type", "application/json")
			if tc.name != "missing cookie" {
				req.AddCookie(&http.Cookie{Name: "iceslab_auth", Value: "fixture"})
			}
			switch tc.name {
			case "bearer and cookie":
				req.Header.Set("Authorization", "Bearer fixture-marker")
			case "cross origin":
				req.Header.Set("Origin", "https://other.invalid")
			case "duplicate origin":
				req.Header.Add("Origin", origin)
			case "missing origin":
				req.Header.Del("Origin")
			case "wrong media":
				req.Header.Set("Content-Type", "text/plain")
			}
			reply := httptest.NewRecorder()
			mux.ServeHTTP(reply, req)
			if reply.Code != tc.status || reply.Header().Get("Cache-Control") != "private, no-store" || strings.Contains(reply.Body.String(), "fixture-marker") {
				t.Fatalf("status %d, cache %q, want private refusal %d", reply.Code, reply.Header().Get("Cache-Control"), tc.status)
			}
		})
	}
}

func TestProductAccessInputsAndOwnership(t *testing.T) {
	id, product, owner := uuid.New(), uuid.New(), uuid.New()
	decode := func(raw string, assignment, allowed bool) productAccessChange {
		t.Helper()
		change, ok := parseProductAccess(&productAccessInput{ID: id.String(), RawBody: []byte(raw)}, assignment)
		if ok != allowed {
			t.Fatalf("assignment=%t accepted=%t, want %t", assignment, ok, allowed)
		}
		return change
	}
	if change := decode(`{"expectedVersion":9007199254740993,"bindingIds":[]}`, false, true); change.expected != 9007199254740993 || len(change.bindingIDs) != 0 {
		t.Fatal("disable lost exact int64 version")
	}
	for _, raw := range []string{
		`{"expectedVersion":0,"bindingIds":null}`, `{"expectedVersion":-1,"bindingIds":[]}`,
		`{"expectedVersion":1.2,"bindingIds":[]}`, `{"expectedVersion":9223372036854775808,"bindingIds":[]}`,
		`{"expectedVersion":1,"BindingIds":[]}`, `{"expectedVersion":0,"bindingIds":[null]}`,
		`{"expectedVersion":0,"bindingIds":["` + id.String() + `","` + strings.ToUpper(id.String()) + `"]}`,
	} {
		decode(raw, false, false)
	}
	body := `{"expectedVersion":1,"productId":"` + product.String() + `","denied":false,"revoked":false,"userId":"` + owner.String() + `"}`
	a := *decode(body, true, true).assignment
	squad := *decode(strings.Replace(body, "userId", "squadId", 1), true, true).assignment
	if a.UserID != owner || squad.SquadID != owner || a.SquadID != uuid.Nil || squad.UserID != uuid.Nil {
		t.Fatal("incorrect owner")
	}
	for _, raw := range []string{
		strings.Replace(body, "userId", "owner", 1),
		strings.Replace(body, "false", "null", 1),
		strings.Replace(body, `"denied":false,`, "", 1),
		strings.Replace(body, "}", `,"squadId":"`+owner.String()+`"}`, 1),
		strings.Replace(body, "}", `,"expiresAt":"fixture"}`, 1),
	} {
		decode(raw, true, false)
	}
	for _, original := range []productaccess.Assignment{
		squad, {ID: id, UserID: owner, ProductID: product, LeaseID: uuid.New()}, {ID: id, UserID: owner, ProductID: product, ExpiresAt: time.Unix(10, 0)},
	} {
		var effects productAccessEffects
		if err := effects.assignmentOwners(&productaccess.Policy{Assignments: []productaccess.Assignment{original}}, a); !errors.Is(err, productaccess.ErrConflict) {
			t.Fatal("owner substitution or conversion to ordinary access accepted")
		}
	}
}

func TestProductAccessViewAndNodeEffects(t *testing.T) {
	product, old, current, next := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	policy := &productaccess.Policy{Bindings: []productaccess.Binding{
		{ProductID: product, NodeID: old, BindingID: uuid.New(), Version: 1},
		{ProductID: product, NodeID: current, BindingID: uuid.New(), Version: 2, Active: true},
	}}
	effects := productAccessEffects{nodes: make(map[uuid.UUID]bool)}
	effects.productNodes(policy, product, []productaccess.Binding{{NodeID: next}, {NodeID: current}})
	if len(effects.nodes) != 3 || !effects.nodes[old] || !effects.nodes[current] || !effects.nodes[next] {
		t.Fatal("handover must queue prior and new nodes exactly once")
	}
	policy.Bindings[1].Active = false
	policy.Assignments = []productaccess.Assignment{{ProductID: product, ID: uuid.New(), UserID: uuid.New(), LeaseID: uuid.New(), LeaseVersion: 1, Revoked: true}}
	view, err := readProductAccess(t.Context(), nil, policy, kernel.SystemClock{})
	if err != nil || len(view.Products) != 1 || view.Products[0].Version != 2 || len(view.Products[0].BindingIDs) != 0 {
		t.Fatal("disabled product lost its identity or version")
	}
	blob, err := json.Marshal(view)
	if err != nil || strings.Contains(string(blob), policy.Assignments[0].LeaseID.String()) || !strings.Contains(string(blob), `"leaseVerified":false`) {
		t.Fatal("private lease exposed or marked verified")
	}
}
