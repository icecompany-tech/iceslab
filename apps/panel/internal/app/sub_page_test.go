package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/publicsub"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/subpage"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

type pageClockFunc func() time.Time

func (f pageClockFunc) Now() time.Time { return f() }

func TestBrowserAndPageAPIUseSameAccountAndNoFetchHistory(t *testing.T) {
	const token = "synthetic-page-token"
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	clock := kernel.FixedClock(now)
	m := mirror.New(clock)
	limit := int32(2)
	u := contract.UserRecord{ID: uuid.NewString(), Username: "test<reader>", Status: "active", TokenSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(token))), HWID: &contract.HWIDSnapshot{Limit: &limit}}
	u.Credentials.XrayUUID = "internal-uuid-do-not-serialize"
	config := &snapshot.DirectSettings{Page: &snapshot.PageSettings{DefaultLocale: "en", PublicHost: "public.fixture.test"}, Public: &snapshot.PublicSettings{BrandName: "Browser fixture", UpdateIntervalHours: 24}, Full: &snapshot.FullSettings{RequestPolicy: &snapshot.RequestPolicy{DefaultFormat: "plain", ExtendedFrames: true}, ClientFormats: true, RoutingPreset: "proxy-all"}}
	save := func() {
		t.Helper()
		if err := m.Apply("v", snapshot.Snapshot{DirectSettings: config, DirectHosts: []snapshot.DirectHost{}, Users: []contract.UserRecord{u}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	save()
	log := new(publicRequestLog)
	h := subscriptionHTTP{devices: newDevicePatterns(), held: m, queue: log, clock: clock, prefix: "/join", origin: "https://fallback.fixture.test"}
	doc := publicPageContract()
	mux := http.NewServeMux()
	mux.Handle("/join/", h)
	mux.HandleFunc(publicPagePath, h.servePageAPI)
	get := func(method, path, accept string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Accept", accept)
		r.Host = "foreign.fixture.test"
		r.Header.Set("X-Forwarded-Host", r.Host)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if strings.HasPrefix(path, publicPagePath) {
			op := doc.Paths[pageEndpoint].Get
			if method == http.MethodHead {
				op = doc.Paths[pageEndpoint].Head
			}
			resp := op.Responses[strconv.Itoa(w.Code)]
			if resp == nil {
				t.Fatalf("undocumented page status %d", w.Code)
			}
			for name, header := range resp.Headers {
				if header.Required && w.Header().Get(name) == "" {
					t.Fatalf("%s %d missing %s", method, w.Code, name)
				}
			}
			if method == http.MethodGet {
				checkPageResponse(t, doc, w.Code, w.Body.Bytes())
			}
			if w.Header().Get("Cache-Control") != "private, no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" {
				t.Fatal("public response missing privacy headers")
			}
		}
		if strings.Contains(w.Body.String(), r.Host) || strings.Contains(w.Body.String(), u.Credentials.XrayUUID) {
			t.Fatal("request host or internal credential present")
		}
		return w
	}
	for _, bad := range []string{"short", token + "?topN=33", token + "?lang=unsupported", token + "?protocols=unsupported"} {
		if w := get("GET", publicPagePath+bad, "application/json"); w.Code != 400 {
			t.Fatal("invalid request status", w.Code)
		}
	}
	if w := get("GET", publicPagePath+token+"?format=mihomo&template=absent", "application/json"); w.Code != 404 || !strings.Contains(w.Body.String(), "TEMPLATE_NOT_FOUND") {
		t.Fatal("unknown template status", w.Code)
	}
	denied := h
	denied.check = func(context.Context, devicePayload) (contract.HWIDCheck, error) {
		return contract.HWIDCheck{Status: "denied", Active: 2, Limit: &limit}, nil
	}
	req := httptest.NewRequest(http.MethodGet, publicPagePath+token, nil)
	req.Header.Set("X-Hwid", "synthetic-device")
	refused := httptest.NewRecorder()
	denied.servePageAPI(refused, req)
	if refused.Code != 403 {
		t.Fatal("expected device limit refusal", refused.Code)
	}
	checkPageResponse(t, doc, refused.Code, refused.Body.Bytes())
	for _, status := range []string{"active", "expired", "disabled", "limited", "revoked"} {
		u.Status = status
		if status == "revoked" {
			u.Status = "active"
			u.RevokedAt = &now
		}
		save()
		want := 403
		if status == "active" {
			want = 200
		}
		for _, api := range []bool{false, true} {
			path, accept := "/join/"+token, "text/html"
			if api {
				path, accept = publicPagePath+token, "application/json"
			}
			w := get("GET", path+"?lang=ru", accept)
			if w.Code != want || w.Header().Get("Referrer-Policy") != "no-referrer" || w.Header().Get("X-Hwid-Active") != "0/2" || (api && w.Header().Get("Cache-Control") != "private, no-store") {
				t.Fatal(status, api, w.Code, w.Header())
			}
			if (w.Header().Get("Profile-Update-Interval") != "") != (want == 200) {
				t.Fatal("metadata on wrong state", status)
			}
			body := w.Body.String()
			if api {
				var v subpage.View
				if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || v.Lang != "ru" || v.User.Status != status || v.User.Username != u.Username {
					t.Fatal(status, err)
				}
				if len(v.CarriedFormats) != 0 || len(v.Protocols) != 0 {
					t.Fatal("unexpected endpoint")
				}
				if status != "revoked" && v.SubURL != "https://public.fixture.test/join/"+token {
					t.Fatal("bad public URL", status)
				}
			} else if !strings.Contains(body, `lang="ru"`) || !strings.Contains(body, "test&lt;reader&gt;") {
				t.Fatal("wrong HTML", status)
			}
			if status == "revoked" && strings.Contains(body, token) {
				t.Fatal("revoked page echoed the token")
			}
			head := get("HEAD", path+"?lang=ru", accept)
			if head.Code != want || head.Body.Len() != 0 {
				t.Fatal("HEAD", status, head.Code)
			}
		}
	}
	for _, path := range []string{"/join/unknown-page-token", publicPagePath + "unknown-page-token"} {
		w := get("GET", path, "text/html")
		if w.Code != 404 || w.Header().Get("X-Hwid-Active") != "" || strings.Contains(w.Body.String(), "unknown-page-token") || strings.Contains(w.Body.String(), "test&lt;reader&gt;") || strings.Contains(w.Body.String(), `"username"`) {
			t.Fatal("missing subscription disclosed subscriber data")
		}
	}
	u.RevokedAt = nil
	expires := now.Add(time.Microsecond)
	u.ExpireAt = &expires
	save()
	for _, api := range []bool{false, true} {
		next := now
		h.clock = pageClockFunc(func() time.Time {
			at := next
			next = expires
			return at
		})
		path := "/join/" + token
		serve := h.ServeHTTP
		if api {
			path, serve = publicPagePath+token, h.servePageAPI
		}
		for _, want := range []int{http.StatusOK, http.StatusForbidden} {
			r := httptest.NewRequest(http.MethodGet, path, nil)
			r.Header.Set("Accept", "text/html")
			w := httptest.NewRecorder()
			serve(w, r)
			if w.Code != want || (api && !strings.Contains(w.Body.String(), `"username"`)) || (!api && !strings.Contains(w.Body.String(), "<!DOCTYPE html>") && !strings.Contains(w.Body.String(), "<!doctype html>")) {
				t.Fatalf("at expiration: api=%v, want %d page, got %d %s", api, want, w.Code, w.Header().Get("Content-Type"))
			}
		}
	}
	u.ExpireAt = nil
	config.Page = nil
	save()
	if w := get("GET", publicPagePath+token, "application/json"); w.Code != 503 || w.Header().Get("Retry-After") != "5" {
		t.Fatal("old snapshot must signal unavailable page data", w.Code)
	}
	if len(log.formats) != 0 || log.touches != 0 || log.enrollments != 0 {
		t.Fatal("browser/API generated a fetch or device event", log)
	}
}

func TestSubscriptionPageLanguage(t *testing.T) {
	for _, tc := range []struct{ explicit, def, page, header, want string }{
		{"ru", "en", "", "en", "ru"}, {"", "en", "", "ru", "en"}, {"", "en", "ru", "en", "en"},
		{"", "", "ru", "de,ru;q=0", "ru"}, {"", "", "", "ru-RU;q=0.4, en;q=0.65", "en"},
		{"", "", "", "en;q=bogus,ru;q=1", "ru"}, {"", "", "", "de", "en"},
	} {
		if got := pageLanguage(publicsub.Query{Lang: tc.explicit, AcceptLanguage: tc.header}, &snapshot.PageSettings{DefaultLocale: tc.def, PageLocale: tc.page}); got != tc.want {
			t.Errorf("%+v: %s", tc, got)
		}
	}
}
