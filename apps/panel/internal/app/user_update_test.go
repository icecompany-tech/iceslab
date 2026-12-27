package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/clientip"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/gate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

type countedUserUpdate struct {
	calls      int
	restricted bool
	linkAction string
	linkUser   uuid.UUID
	linkErr    error
}

func (s *countedUserUpdate) UpdateUser(ctx context.Context, _ uuid.UUID, _ users.UpdateUserInput) (users.User, error) {
	s.calls++
	s.restricted = kernel.RestrictedReply(ctx)
	return users.User{}, nil
}

func (s *countedUserUpdate) RevokeSubscription(ctx context.Context, id uuid.UUID) (users.User, error) {
	s.linkAction = "revoke"
	return s.linkResult(ctx, id)
}

func (s *countedUserUpdate) RotateSubscription(ctx context.Context, id uuid.UUID) (users.User, error) {
	s.linkAction = "rotate-subscription"
	return s.linkResult(ctx, id)
}

func (s *countedUserUpdate) ResetTraffic(ctx context.Context, id uuid.UUID) (users.User, error) {
	s.linkAction = "reset-traffic"
	return s.linkResult(ctx, id)
}

func (s *countedUserUpdate) linkResult(ctx context.Context, id uuid.UUID) (users.User, error) {
	s.calls++
	s.linkUser = id
	s.restricted = kernel.RestrictedReply(ctx)
	return users.User{ID: id, SubscriptionToken: "synthetic-link"}, s.linkErr
}

func userEditParts(t *testing.T) Parts {
	t.Helper()
	cache := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: cache.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	return Parts{
		Settings: settings.Settings{HoneypotBanTTL: time.Hour, CORSOrigins: []string{"https://panel.test"}},
		Gates:    gate.NewStore(client), Alerts: &alerts{}, Client: clientip.New(0),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Version: "test",
	}
}

func TestUserUpdateStandAdmission(t *testing.T) {
	const path = "/api/users/00000000-0000-4000-8000-000000000001"
	p := userEditParts(t)
	token := func(scope string, ops []string) *kernel.TokenGrant {
		return &kernel.TokenGrant{Scopes: []string{scope}, Operations: ops}
	}
	for _, tc := range []struct {
		name       string
		auth       string
		grant      *kernel.TokenGrant
		payload    string
		path       string
		status     int
		restricted bool
	}{
		{"no credentials precedes JSON", "", nil, "{", path, 401, false},
		{"read token refused before UUID", "Bearer fixture", token("users:read", nil), "{}", "/api/users/bad", 403, false},
		{"explicit selection cannot grant PUT", "Bearer fixture", token("*", []string{"PUT /api/users/:id"}), "{}", path, 403, false},
		{"empty selection", "Bearer fixture", token("users:write", []string{}), "{}", path, 403, false},
		{"invalid JSON precedes scope refusal", "Bearer fixture", token("users:read", nil), "{", path, 400, false},
		{"body schema follows scope", "Bearer fixture", token("users:read", nil), "[]", path, 403, false},
		{"bad uuid after authentication", "Bearer fixture", nil, "{}", "/api/users/bad", 400, false},
		{"scoped write", "Bearer fixture", token("users:write", nil), "{}", path, 200, true},
		{"legacy token", "Bearer fixture", &kernel.TokenGrant{}, "{}", path, 200, false},
		{"session", "Bearer fixture", nil, "{}", path, 200, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p.Auth = shadowVerifier{grant: tc.grant}
			writer := &countedUserUpdate{}
			h := NewUserUpdateHandler(p, writer)
			r := httptest.NewRequest(http.MethodPut, tc.path, strings.NewReader(tc.payload))
			r.Header.Set("Authorization", tc.auth)
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Origin", "https://panel.test")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			wantCalls := 0
			if tc.status == 200 {
				wantCalls = 1
			}
			if w.Code != tc.status || writer.calls != wantCalls || writer.restricted != tc.restricted {
				t.Fatalf("status=%d writes=%d restricted=%v", w.Code, writer.calls, writer.restricted)
			}
			if w.Header().Get("Access-Control-Allow-Origin") != "https://panel.test" {
				t.Fatal("missing CORS policy")
			}
		})
	}
}

func TestUserActions(t *testing.T) {
	const id = "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA"
	p := userEditParts(t)
	write := &kernel.TokenGrant{Scopes: []string{"users:write"}}
	read := &kernel.TokenGrant{Scopes: []string{"users:read"}}
	for _, action := range []string{"revoke", "rotate-subscription", "reset-traffic"} {
		selected := &kernel.TokenGrant{Scopes: []string{"*"}, Operations: []string{"POST /api/users/:id/" + action}}
		tests := []struct {
			name    string
			auth    string
			grant   *kernel.TokenGrant
			inputID string
			payload string
			err     error
			status  int
			code    string
			calls   int
		}{
			{"session without body", "Bearer fixture", nil, id, "", nil, 200, "", 1},
			{"empty JSON edit", "Bearer fixture", nil, id, " \t\n", nil, 200, "", 1},
			{"write scope and ignored payload", "Bearer fixture", write, id, `{"id":"ignored","status":"disabled"}`, nil, 200, "", 1},
			{"unauthenticated", "", nil, id, "{", nil, 401, "UNAUTHORIZED", 0},
			{"bad JSON before scope", "Bearer fixture", read, id, "{", nil, 400, "REQUEST_REJECTED", 0},
			{"read scope denied", "Bearer fixture", read, "bad", "", nil, 403, "FORBIDDEN", 0},
			{"unselectable operation", "Bearer fixture", selected, id, "", nil, 403, "FORBIDDEN", 0},
			{"invalid UUID", "Bearer fixture", write, "bad", "", nil, 400, "VALIDATION_ERROR", 0},
			{"missing user", "Bearer fixture", nil, id, "", users.ErrMembershipUserNotFound, 404, "NOT_FOUND", 1},
			{"failed transaction", "Bearer fixture", nil, id, "", errors.New("private database detail"), 500, "INTERNAL_ERROR", 1},
		}
		for _, tc := range tests {
			t.Run(action+"/"+tc.name, func(t *testing.T) {
				p.Auth = shadowVerifier{grant: tc.grant}
				writer := &countedUserUpdate{linkErr: tc.err}
				h := NewUserUpdateHandler(p, writer)
				r := httptest.NewRequest(http.MethodPost, "/api/users/"+tc.inputID+"/"+action, strings.NewReader(tc.payload))
				r.Header.Set("Authorization", tc.auth)
				if tc.payload != "" {
					r.Header.Set("Content-Type", "application/json")
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				answer := body(t, w)
				if w.Code != tc.status || writer.calls != tc.calls {
					t.Fatalf("status=%d, writer calls=%d", w.Code, writer.calls)
				}
				if tc.calls != 0 && (writer.linkAction != action || writer.linkUser != uuid.MustParse(id)) {
					t.Fatal("incorrect action or user")
				}
				if tc.status == 200 {
					if answer["subscriptionToken"] != "synthetic-link" || writer.restricted != (tc.grant == write) {
						t.Fatal("unexpected success DTO or principal")
					}
				} else if answer["error"] != tc.code || strings.Contains(w.Body.String(), "private database detail") {
					t.Errorf("unexpected error code or unmasked error")
				}
				if tc.status == 404 && answer["message"] != "User "+id+" not found" {
					t.Error("missing-user response lost original ID")
				}
			})
		}
	}
}

// Exercise net/http's parsed framing on the listener. In particular, a zero-byte
// stream with unknown length reaches the server as chunked in HTTP/1.1.
func TestUserActionRequestFraming(t *testing.T) {
	p := userEditParts(t)
	p.Auth = shadowVerifier{}
	for _, action := range []string{"revoke", "rotate-subscription", "reset-traffic"} {
		t.Run(action, func(t *testing.T) {
			writer := &countedUserUpdate{}
			h := NewUserUpdateHandler(p, writer)
			handled := make(chan struct{}, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				h.ServeHTTP(w, r)
				handled <- struct{}{}
			}))
			t.Cleanup(server.Close)
			for _, tc := range []struct {
				name    string
				chunked bool
				media   []string
				status  int
			}{
				{"ordinary POST without a body", false, nil, 200},
				{"empty JSON", false, []string{"application/json"}, 200},
				{"empty media type", false, []string{""}, 415},
				{"stream without media type", true, nil, 415},
				{"empty JSON stream", true, []string{"application/json"}, 200},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var stream io.Reader
					if tc.chunked {
						stream = io.NopCloser(strings.NewReader(""))
					}
					req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/api/users/00000000-0000-4000-8000-000000000001/"+action, stream)
					if err != nil {
						t.Fatal(err)
					}
					req.Header.Set("Authorization", "Bearer fixture")
					if tc.media != nil {
						req.Header["Content-Type"] = tc.media
					}
					before := writer.calls
					response, err := server.Client().Do(req)
					if err != nil {
						t.Fatal(err)
					}
					<-handled
					if err := response.Body.Close(); err != nil {
						t.Fatal(err)
					}
					want := before
					if tc.status == http.StatusOK {
						want++
					}
					if response.StatusCode != tc.status || writer.calls != want {
						t.Fatalf("status=%d, writes=%d", response.StatusCode, writer.calls-before)
					}
				})
			}
		})
	}
}

func TestUserUpdateRemainsOwnedByFastifyOnPublicEdge(t *testing.T) {
	for _, probe := range []bool{false, true} {
		for _, tc := range []struct{ method, path string }{
			{http.MethodPut, "/api/users/id"},
			{http.MethodPost, "/api/users/id/revoke"},
			{http.MethodPost, "/api/users/id/rotate-subscription"},
			{http.MethodPost, "/api/users/id/reset-traffic"},
		} {
			s := newStand(t, standOptions{probe: probe, upstream: func(w http.ResponseWriter, r *http.Request) {
				if r.Method != tc.method || r.URL.Path != tc.path {
					t.Error("wrong upstream route")
				}
				w.WriteHeader(http.StatusConflict)
			}})
			w := s.do(tc.method, tc.path, nil)
			if w.Code != http.StatusConflict || s.backend.calls != 1 {
				t.Fatalf("probe=%v path=%s status=%d attempts=%d", probe, tc.path, w.Code, s.backend.calls)
			}
		}
	}
}

func TestTelegramOwnerEditOrigin(t *testing.T) {
	const path = "/api/users/00000000-0000-4000-8000-000000000001"
	const local = "https://panel.test"
	p := userEditParts(t)
	p.Settings.CORSOrigins = []string{local, "https://Admin.test:443", "http://[::1]:80", "https://stand.test:8443",
		"https://padded.test:0443", "http://padded.test:00080", "https://custom.test:08443", "https://invalid.test:65536"}
	for _, tc := range []struct {
		name    string
		origins []string
		scope   string
		want    int
	}{
		{"missing", nil, "", 403},
		{"opaque", []string{"null"}, "", 403},
		{"foreign", []string{"https://foreign.example.test"}, "", 403},
		{"duplicate", []string{local, local}, "", 403},
		{"trusted", []string{local}, "", 200},
		{"default HTTPS port", []string{"https://admin.test"}, "", 200},
		{"default HTTP port IPv6", []string{"http://[::1]"}, "", 200},
		{"explicit custom port", []string{"https://stand.test:8443"}, "", 200},
		{"missing custom port", []string{"https://stand.test"}, "", 403},
		{"foreign port", []string{"https://admin.test:8443"}, "", 403},
		{"foreign scheme", []string{"http://admin.test"}, "", 403},
		{"padded HTTPS port", []string{"https://padded.test"}, "", 200},
		{"padded HTTP port", []string{"http://padded.test"}, "", 200},
		{"padded custom port", []string{"https://custom.test:8443"}, "", 200},
		{"padded input rejected", []string{"https://custom.test:08443"}, "", 403},
		{"out of range", []string{"https://invalid.test:65536"}, "", 403},
		{"token write", nil, "users:write", 200},
		{"token read", nil, "users:read", 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var grant *kernel.TokenGrant
			if tc.scope != "" {
				grant = &kernel.TokenGrant{Scopes: []string{tc.scope}}
			}
			p.Auth = shadowVerifier{grant: grant}
			writer := &countedUserUpdate{}
			h := NewUserUpdateHandler(p, writer)
			r := httptest.NewRequest(http.MethodPut, path, strings.NewReader(`{"telegramId":null}`))
			r.Header.Set("Authorization", "Bearer fixture")
			r.Header.Set("Content-Type", "application/json")
			for _, origin := range tc.origins {
				r.Header.Add("Origin", origin)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			calls := 0
			if tc.want == 200 {
				calls = 1
			}
			if w.Code != tc.want || writer.calls != calls {
				t.Fatalf("status %d writes %d", w.Code, writer.calls)
			}
		})
	}
}
