package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/gate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

func TestSharedRecoveryDedicatedConflict(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*sharedRecovery)
		want   error
	}{
		{name: "confirmed dedicated conflict"},
		{name: "physical loss still allowed", change: func(r *sharedRecovery) {
			r.inventory.Addresses[0].Up = false
			r.state.Candidates[0].DedicatedConflict = false
		}},
		{name: "regular live address", change: func(r *sharedRecovery) {
			r.state.Candidates[0].DedicatedConflict = false
		}, want: exitrights.ErrConflict},
		{name: "healthy live address", change: func(r *sharedRecovery) {
			r.state.Candidates[0].Healthy = true
		}, want: exitrights.ErrConflict},
		{name: "live tunnel address", change: func(r *sharedRecovery) {
			r.inventory.Addresses[0].Kind = "tunnel"
		}, want: exitrights.ErrConflict},
		{name: "unconfirmed observation", change: func(r *sharedRecovery) {
			r.inventory.Addresses[0].State = "unverified"
		}, want: exitrights.ErrConflict},
		{name: "unconfirmed candidate", change: func(r *sharedRecovery) {
			r.state.Candidates[0].Confirmed = false
		}, want: exitrights.ErrConflict},
		{name: "changed public IP", change: func(r *sharedRecovery) {
			r.inventory.Addresses[0].PublicIP = "1.1.1.1"
		}, want: exitrights.ErrConflict},
		{name: "different candidate ID", change: func(r *sharedRecovery) {
			r.state.Candidates[0].ID = uuid.NewString()
		}, want: exitrights.ErrConflict},
		{name: "different candidate node", change: func(r *sharedRecovery) {
			r.state.Candidates[0].NodeID = uuid.NewString()
		}, want: exitrights.ErrConflict},
		{name: "stale inventory", change: func(r *sharedRecovery) {
			r.inventory.Status = "stale"
		}, want: exitrights.ErrUnavailable},
		{name: "expired observation", change: func(r *sharedRecovery) {
			r.inventory.ObservedAt = time.Now().UTC().Add(-addressinventory.MaxAge - time.Second).Format(time.RFC3339Nano)
		}, want: exitrights.ErrConflict},
		{name: "foreign slot product", change: func(r *sharedRecovery) {
			r.state.Assignments[0].Product = uuid.NewString()
		}, want: exitrights.ErrConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := dedicatedConflictRecoveryFixture()
			if tc.change != nil {
				tc.change(&r)
			}
			requests, err := r.requests()
			if !errors.Is(err, tc.want) {
				t.Fatalf("recovery requests error = %v, want %v", err, tc.want)
			}
			if tc.want != nil {
				if len(requests) != 0 {
					t.Fatal("refused recovery yielded requests")
				}
				return
			}
			row := r.state.Assignments[0]
			if len(requests) != 1 || requests[0].UserID != row.UserID || requests[0].SquadID != row.SquadID ||
				requests[0].Product != row.Product || !requests[0].ACL.BaseProducts[row.Product] || r.slots[row.UserID] != row {
				t.Fatal("recovery did not retain the exact slot and its existing request scope")
			}
		})
	}
}

func TestSharedPoolDedicatedConflictReadOnly(t *testing.T) {
	r := dedicatedConflictRecoveryFixture()
	for _, conflict := range []bool{true, false} {
		r.state.Candidates[0].DedicatedConflict = conflict
		v := r.view(r.state)
		data, err := json.Marshal(v.Candidates[0])
		if err != nil {
			t.Fatal("could not encode shared candidate")
		}
		var fields map[string]any
		if err := json.Unmarshal(data, &fields); err != nil || fields["confirmed"] != true || fields["healthy"] != false {
			t.Fatal("invalid shared candidate projection")
		}
		if _, present := fields["dedicatedConflict"]; present {
			t.Fatal("the existing shared pool response exposed the internal conflict reason")
		}
	}
	r.state.Candidates[0].DedicatedConflict = true
	r.inventory.Addresses[0].PublicIP = "1.1.1.1"
	data, err := json.Marshal(r.view(r.state).Candidates[0])
	if err != nil {
		t.Fatal("could not encode shared candidate after its IP changed")
	}
	var changed map[string]any
	if err := json.Unmarshal(data, &changed); err != nil || changed["confirmed"] != false {
		t.Fatal("mismatching inventory IP was reported confirmed")
	}
	if _, present := changed["dedicatedConflict"]; present {
		t.Fatal("the existing shared pool response exposed the internal conflict reason")
	}
	baseline := `{"action":"configure","expectedRevision":1,"softLimit":2,"hardLimit":5,"candidates":[{"addressId":"` + r.change.failedID + `","weight":1`
	if _, ok := parseSharedPoolChange([]byte(baseline + `}]}`)); !ok {
		t.Fatal("baseline configure request was rejected")
	}
	if _, ok := parseSharedPoolChange([]byte(baseline + `,"dedicatedConflict":true}]}`)); ok {
		t.Fatal("configure accepted a client-supplied dedicated conflict")
	}
	if _, ok := parseSharedPoolChange([]byte(baseline + `}],"dedicatedConflict":true}`)); ok {
		t.Fatal("configure accepted a top-level client-supplied dedicated conflict")
	}
	recoveryBase := `{"expectedRevision":1,"failedAddressId":"` + r.change.failedID + `"`
	for _, action := range []string{
		`"action":"preview"`,
		`"action":"commit","digest":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","batchSize":1`,
	} {
		request := recoveryBase + "," + action
		if _, ok := parseRecoveryChange([]byte(request + "}")); !ok {
			t.Fatal("baseline recovery request was rejected")
		}
		if _, ok := parseRecoveryChange([]byte(request + `,"dedicatedConflict":true}`)); ok {
			t.Fatal("recovery accepted a client-supplied dedicated conflict")
		}
	}
}

func TestSharedPoolAvailabilityContract(t *testing.T) {
	const availability = sharedPoolTestPath + "/availability"
	candidateFields := []string{"addressId", "weight", "softLimit", "hardLimit", "healthy", "confirmed", "assigned"}
	admin := kernel.Principal{AdminID: sharedPoolTestProduct, Role: "admin"}
	mux := http.NewServeMux()
	api := humago.New(mux, apiConfig("test"))
	r := dedicatedConflictRecoveryFixture()
	r.inventory.Addresses[0].PublicIP = "1.1.1.1"
	view := r.view(r.state)
	clear := view.Candidates[0]
	clear.AddressID = uuid.NewString()
	clear.DedicatedConflict = false
	view.Candidates = append(view.Candidates, clear)
	calls := 0
	registerSharedPoolRoutes(api, Parts{Auth: releaseAccessVerifier{p: admin}}, sharedPoolTestOrigin,
		func(_ context.Context, id uuid.UUID, change *sharedPoolChange) (sharedPoolView, error) {
			calls++
			if id.String() != sharedPoolTestProduct || (change != nil && change.Action != "assign") {
				t.Fatal("request used incorrect read or write inputs")
			}
			return view, nil
		})

	const assign = `{"action":"assign","expectedRevision":1,"userId":"` + sharedPoolTestUser + `","squadId":"` + sharedPoolTestSquad + `"}`
	for _, route := range []struct {
		method, path, body string
		conflict           bool
	}{
		{http.MethodGet, sharedPoolTestPath, "", false},
		{http.MethodPut, sharedPoolTestPath, assign, false},
		{http.MethodGet, availability, "", true},
	} {
		req := sharedPoolTestRequest(route.method, route.path, route.body)
		reply := httptest.NewRecorder()
		before := calls
		mux.ServeHTTP(reply, req)
		if reply.Code != http.StatusOK || reply.Header().Get("Cache-Control") != "private, no-store" || calls != before+1 {
			t.Errorf("%s %s: HTTP %d or invalid cache policy/operation count", route.method, route.path, reply.Code)
			continue
		}
		var body struct {
			Candidates []map[string]any `json:"candidates"`
		}
		if err := json.Unmarshal(reply.Body.Bytes(), &body); err != nil || len(body.Candidates) != 2 {
			t.Fatal("could not read both candidate DTOs")
		}
		for i, row := range body.Candidates {
			want := route.conflict && i == 0
			value, exists := row["dedicatedConflict"]
			if exists != want || want && value != true || row["confirmed"] != false {
				t.Errorf("%s %s: candidate %d leaked or lost its conflict state", route.method, route.path, i)
			}
			wantFields := len(candidateFields)
			if want {
				wantFields++
			}
			if len(row) != wantFields {
				t.Errorf("%s %s: candidate %d has %d fields, want %d", route.method, route.path, i, len(row), wantFields)
			}
			for _, name := range candidateFields {
				if _, found := row[name]; !found {
					t.Errorf("%s %s: candidate is missing %s", route.method, route.path, name)
				}
			}
		}
	}

	op := api.OpenAPI().Paths[sharedPoolPath+"/availability"]
	if op == nil || op.Get == nil || op.Get.OperationID != "getProductSharedPoolAvailability" {
		t.Fatal("missing shared pool availability operation")
	}
	doc := api.OpenAPI()
	schema := op.Get.Responses["200"].Content["application/json"].Schema
	body := doc.Components.Schemas.SchemaFromRef(schema.Ref)
	candidate := doc.Components.Schemas.SchemaFromRef(body.Properties["candidates"].Items.Ref)
	if len(candidate.Properties) != len(candidateFields)+1 || len(candidate.Required) != len(candidateFields) {
		t.Errorf("availability OpenAPI candidate has %d properties and %d required, want 8 and 7", len(candidate.Properties), len(candidate.Required))
	}
	for _, name := range candidateFields {
		if candidate.Properties[name] == nil || !slices.Contains(candidate.Required, name) {
			t.Errorf("availability OpenAPI candidate is missing required property %s", name)
		}
	}
	if conflict := candidate.Properties["dedicatedConflict"]; conflict == nil || conflict.Type != "boolean" || slices.Contains(candidate.Required, "dedicatedConflict") {
		t.Error("availability OpenAPI candidate must expose dedicatedConflict as an optional boolean")
	}

	before := calls
	req := sharedPoolTestRequest(http.MethodGet, availability, "")
	req.Header.Del("Cookie")
	reply := httptest.NewRecorder()
	mux.ServeHTTP(reply, req)
	if reply.Code != http.StatusForbidden || calls != before {
		t.Fatal("availability was callable without the interactive session cookie")
	}
}

func TestSharedPoolAvailabilityErrors(t *testing.T) {
	const availability = sharedPoolTestPath + "/availability"
	for _, tc := range []struct {
		name, code      string
		status          int
		refusal         *kernel.Refusal
		backendErr      error
		invalidID       bool
		authorization   bool
		rateLimited     bool
		rateUnavailable bool
	}{
		{name: "invalid ID", code: "INVALID_SHARED_POOL", status: 400, invalidID: true},
		{name: "authentication refusal", code: "UNAUTHORIZED", status: 401, refusal: kernel.Refuse(auth.CodeUnauthorized, "Missing or invalid token")},
		{name: "Authorization header", code: "ADMIN_SESSION_REQUIRED", status: 403, authorization: true},
		{name: "product access refusal", code: "FORBIDDEN", status: 403, backendErr: exitrights.ErrNoAccess},
		{name: "revision conflict", code: "SHARED_POOL_CHANGED", status: 409, backendErr: exitrights.ErrConflict},
		{name: "unavailable reservation", code: "SHARED_POOL_UNAVAILABLE", status: 409, backendErr: exitrights.ErrUnavailable},
		{name: "rate limit", code: "RATE_LIMITED", status: 429, rateLimited: true},
		{name: "read failure", code: "INTERNAL_ERROR", status: 500, backendErr: errors.New("fixture failure")},
		{name: "authentication unavailable", code: "AUTH_UNAVAILABLE", status: 503, refusal: kernel.Refuse(auth.CodeUnavailable, "Session check unavailable")},
		{name: "rate limiter unavailable", code: "GATE_UNAVAILABLE", status: 503, rateUnavailable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			api := humago.New(mux, apiConfig("test"))
			called := false
			registerSharedPoolRoutes(api, Parts{Auth: &fakeVerifier{refusal: tc.refusal}}, sharedPoolTestOrigin,
				func(context.Context, uuid.UUID, *sharedPoolChange) (sharedPoolView, error) {
					called = true
					return sharedPoolView{}, tc.backendErr
				})

			path := availability
			if tc.invalidID {
				path = "/api/product-access/products/invalid/shared-pool/availability"
			}
			req := sharedPoolTestRequest(http.MethodGet, path, "")
			if tc.authorization {
				req.Header.Set("Authorization", "Bearer fixture")
			}
			var handler http.Handler = mux
			if tc.rateLimited || tc.rateUnavailable {
				rate := availabilityRateFixture{}
				if tc.rateUnavailable {
					rate.err = errors.New("fixture unavailable")
				}
				edge := gate.NewEdge(gate.EdgeOptions{
					Store: rate, ClientOf: func(*http.Request) string { return "192.0.2.1" }, Logger: slog.Default(),
				})
				handler = edge.RouteLimits(mux, func(*http.Request) bool { return true })
			}
			reply := httptest.NewRecorder()
			handler.ServeHTTP(reply, req)
			media, _, err := mime.ParseMediaType(reply.Header().Get("Content-Type"))
			if reply.Code != tc.status || err != nil || media != "application/json" || called != (tc.backendErr != nil) {
				t.Fatalf("HTTP %d, media %q, read called %v", reply.Code, media, called)
			}
			var body struct {
				Error             string `json:"error"`
				RetryAfterSeconds int    `json:"retryAfterSeconds"`
			}
			if err := json.Unmarshal(reply.Body.Bytes(), &body); err != nil || body.Error != tc.code {
				t.Fatalf("expected JSON error code %s", tc.code)
			}

			op := api.OpenAPI().Paths[sharedPoolAvailabilityPath].Get
			if len(op.Security) != 1 || len(op.Security[0]) != 1 || op.Security[0]["OperatorCookie"] == nil {
				t.Error("availability must document cookie authentication only")
			}
			response := op.Responses[strconv.Itoa(tc.status)]
			if response == nil || len(response.Content) != 1 || response.Content[media] == nil {
				t.Fatalf("availability must document HTTP %d as %s", tc.status, media)
			}
			schema := response.Content[media].Schema
			if schema == nil || schema.Properties["error"] == nil || schema.Properties["error"].Type != "string" ||
				!slices.Contains(schema.Required, "error") || !slices.Contains(schema.Properties["error"].Enum, any(tc.code)) {
				t.Fatalf("HTTP %d must document error code %s", tc.status, tc.code)
			}
			if tc.rateLimited {
				retryAfter := response.Headers["Retry-After"]
				delay := schema.Properties["retryAfterSeconds"]
				if reply.Header().Get("Retry-After") != "17" || body.RetryAfterSeconds != 17 ||
					retryAfter == nil || retryAfter.Schema == nil || retryAfter.Schema.Type != "integer" || delay == nil || delay.Type != "integer" {
					t.Error("HTTP 429 must return and document both retry delays")
				}
			}
		})
	}
}

type availabilityRateFixture struct{ err error }

func (availabilityRateFixture) Banned(context.Context, string) (bool, error) { return false, nil }
func (availabilityRateFixture) Ban(context.Context, string, time.Duration) (bool, error) {
	return false, nil
}

func (f availabilityRateFixture) CountRequest(context.Context, string) (gate.LimitVerdict, error) {
	return gate.LimitVerdict{ResetSeconds: 17, TTL: 17 * time.Second}, f.err
}

func TestSharedPoolGuardRejectsChangedDedicatedConflict(t *testing.T) {
	r := dedicatedConflictRecoveryFixture()
	locked := r.state
	locked.Candidates = append([]exitrights.Candidate(nil), locked.Candidates...)
	locked.Candidates[0].DedicatedConflict = false
	if err := r.guard(t.Context(), nil, locked); !errors.Is(err, exitrights.ErrConflict) {
		t.Fatalf("guard accepted a changed conflict at the same revision: %v", err)
	}
}

func dedicatedConflictRecoveryFixture() sharedRecovery {
	node, product, address := uuid.New(), uuid.New(), uuid.NewString()
	pool := exitrights.SharedXrayPoolID(product)
	const ip = "8.8.4.4"
	return sharedRecovery{
		change: recoveryChange{failedID: address},
		sharedReservation: sharedReservation{
			sharedProductBinding: sharedProductBinding{PoolID: pool, ProductID: product, Protocol: "xray"},
			binding:              productaccess.Binding{NodeID: node},
			inventory: addressinventory.Inventory{NodeID: node.String(), Status: "ready", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano),
				Addresses: []addressinventory.Address{{ID: address, Up: true, Kind: "host", State: "confirmed", PublicIP: ip}}},
			state: exitrights.SharedState{
				Revision: 1,
				Candidates: []exitrights.Candidate{{ID: address, PoolID: pool, NodeID: node.String(), PublicIP: ip, Scope: exitrights.ScopeShared,
					Confirmed: true, State: exitrights.AddressConfirmed, DedicatedConflict: true}},
				Assignments: []exitrights.Assignment{{CandidateID: address, PoolID: pool, NodeID: node.String(), Product: product.String(),
					UserID: uuid.NewString(), SquadID: uuid.NewString()}},
			},
		},
	}
}
