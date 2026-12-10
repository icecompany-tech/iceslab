package users

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

type emptyRoster struct{ fake }

func (*emptyRoster) where(context.Context, Where) ([]Row, error) { return nil, nil }

func TestRosterRepeatedFiltersAndMissingID(t *testing.T) {
	mux := http.NewServeMux()
	s := &emptyRoster{}
	Register(humago.New(mux, huma.DefaultConfig("test", "1")), New(s, nil, nil, nil, nil, kernel.FixedClock(now)))
	for _, tc := range []struct {
		path   string
		issues []string
	}{
		{"/api/users?tag=a&tag=b&groupId=s&groupId=s&search=a&search=a&page=1&page=2", []string{"page:invalid_type", "search:invalid_type", "groupId:invalid_type", "tag:invalid_type"}},
		{"/api/users?nodeId=none&nodeId=none&online=online&online=online", []string{"nodeId:invalid_union", "online:invalid_value"}},
		{"/api/users?sort=username;&order=%ZZ", []string{"sort:invalid_value", "order:invalid_value"}},
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		var body struct {
			Issues []struct {
				Path []string
				Code string
			}
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusBadRequest {
			t.Fatalf("request %s: status %d, decode %v", tc.path, rec.Code, err)
		}
		var got []string
		for _, issue := range body.Issues {
			got = append(got, issue.Path[0]+":"+issue.Code)
		}
		if !reflect.DeepEqual(got, tc.issues) {
			t.Errorf("%s: issues %v, want %v", tc.path, got, tc.issues)
		}
	}

	const id = "ABABABAB-2222-4222-8222-222222222222"
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/users/"+id, nil))
	var body struct{ Error, Message string }
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != 404 || body.Error != "NOT_FOUND" || body.Message != "User "+id+" not found" {
		t.Errorf("missing user: status %d, response %+v", rec.Code, body)
	}
}

type lookupRoster struct {
	fake
	key     Where
	matches []Row
}

func (s *lookupRoster) where(_ context.Context, key Where) ([]Row, error) {
	s.key = key
	return s.matches, nil
}

func TestNaturalKeysKeepPrecisionAndLookupShape(t *testing.T) {
	s := &lookupRoster{}
	mux := http.NewServeMux()
	RegisterLookups(humago.New(mux, huma.DefaultConfig("test", "1")), New(s, s, s, s, s, kernel.FixedClock(now)))
	const id = int64(9007199254740993)
	stored := id
	s.matches = []Row{{Username: "first", TelegramID: &stored}, {Username: "second", TelegramID: &stored}}
	for _, tc := range []struct {
		path    string
		matches func(Where) bool
	}{
		{"/api/users/by-telegram-id/9007199254740993", func(w Where) bool { return w.TelegramID != nil && *w.TelegramID == id }},
		{"/api/users/by-email/a%2Bb%40example.test", func(w Where) bool { return w.Email != nil && *w.Email == "a+b@example.test" }},
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		var got Found
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 || !tc.matches(s.key) || got.Total != 2 || len(got.Users) != 2 {
			t.Fatalf("%s: unexpected lookup envelope (%d, %v)", tc.path, rec.Code, err)
		}
		for _, u := range got.Users {
			if u.GroupIDs == nil || len(u.GroupIDs) != 0 || u.TelegramID == nil || *u.TelegramID != "9007199254740993" {
				t.Fatal("lookup changed membership shape or integer precision")
			}
		}
	}
	s.matches = nil
	for _, path := range []string{"/api/users/by-username/missing", "/api/users/by-subscription-token/unknown-test-token"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		var got map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 404 || len(got) != 1 || got["error"] != "USER_NOT_FOUND" {
			t.Fatalf("%s: expected a code-only refusal", path)
		}
	}
}

func TestRosterDateFiltersMatchDatabaseMilliseconds(t *testing.T) {
	f, err := readFilter(map[string][]string{"expiresBefore": {"2026-11-01T12:00:00.123999Z"}})
	if err != nil || f.ExpiresBefore == nil || f.ExpiresBefore.Nanosecond() != int(123*time.Millisecond) {
		t.Fatal("date filter did not use the precision of a JavaScript Date")
	}
}
