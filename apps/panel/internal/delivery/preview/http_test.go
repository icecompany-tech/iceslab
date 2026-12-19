package preview

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type fixtureReader func(context.Context) (*snapshot.PublicSettings, *snapshot.PageSettings, error)

type previewFixture struct {
	server *httptest.Server
	cache  *miniredis.Miniredis
}

func startFixture(t *testing.T, reader fixtureReader) previewFixture {
	t.Helper()
	r := miniredis.RunT(t)
	cache := redis.NewClient(&redis.Options{Addr: r.Addr()})
	t.Cleanup(func() { _ = cache.Close() })
	if reader == nil {
		reader = func(context.Context) (*snapshot.PublicSettings, *snapshot.PageSettings, error) {
			savedTitle, savedApps := "Saved title", []string{"happ"}
			return &snapshot.PublicSettings{ProfileTitle: &savedTitle, BrandName: "Panel brand", SupportURL: "https://help.example.test/"},
				&snapshot.PageSettings{DefaultLocale: "ru", PageLocale: "en", PublicHost: "override.example.test", AppIDs: &savedApps,
					DeadTexts: &snapshot.PageDeadTexts{Expired: &snapshot.PageLocalizedText{EN: "Saved expired EN", RU: "Saved expired RU"}}}, nil
		}
	}
	mux := http.NewServeMux()
	server := httptest.NewUnstartedServer(mux)
	t.Cleanup(server.Close)
	api := humago.New(mux, huma.DefaultConfig("Preview fixture", "test"))
	protected := huma.NewGroup(api)
	protected.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		// The native role supplies the actual credential and scope middleware.
		if ctx.Header("X-Fixture-Principal") != "operator" {
			ctx.SetStatus(http.StatusUnauthorized)
			return
		}
		if ctx.Method() == http.MethodPost {
			httpjson.ParseBody(ctx, next)
			return
		}
		next(ctx)
	})
	service, err := newService(cache, reader, func() time.Time { return time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC) },
		Config{PanelOrigin: "http://" + server.Listener.Addr().String() + "/", SubscriptionOrigin: "https://subscription.example.test/", PathPrefix: "/connect"})
	if err != nil {
		t.Fatal(err)
	}
	Register(protected, api, service)
	server.Start()
	return previewFixture{server: server, cache: r}
}

func (f previewFixture) request(t *testing.T, method, path, body, who string, status int) (string, http.Header) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, f.server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal("prepare fixture request")
	}
	if who != "" {
		req.Header.Set("X-Fixture-Principal", who)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatal("send fixture request")
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != status {
		t.Fatalf("%s returned HTTP %d, expected %d", method, resp.StatusCode, status)
	}
	return string(raw), resp.Header
}

func (f previewFixture) mint(t *testing.T, method, path, body, who string) *url.URL {
	t.Helper()
	raw, headers := f.request(t, method, path, body, who, 200)
	var answer ticketReply
	if json.Unmarshal([]byte(raw), &answer) != nil || answer.ExpiresInSeconds != 900 || headers.Get("Cache-Control") != "no-store" {
		t.Fatal("unexpected issue data or headers")
	}
	link, err := url.Parse(answer.URL)
	if err != nil || link.Scheme+"://"+link.Host != f.server.URL || !strings.HasPrefix(link.Path, renderPrefix) {
		t.Fatal("iframe URL did not use the configured panel origin")
	}
	return link
}

func (f previewFixture) page(t *testing.T, path string) string {
	t.Helper()
	html, headers := f.request(t, http.MethodGet, path, "", "", 200)
	if headers.Get("Content-Type") != "text/html; charset=utf-8" || headers.Get("Cache-Control") != "no-store" ||
		headers.Get("Referrer-Policy") != "no-referrer" || !strings.HasPrefix(html, "<!DOCTYPE html>") {
		t.Fatal("unexpected preview HTML response")
	}
	return html
}

func has(t *testing.T, html string, fragments ...string) {
	t.Helper()
	for _, fragment := range fragments {
		if !strings.Contains(html, fragment) {
			t.Errorf("preview missing %q", fragment)
		}
	}
}

func lacks(t *testing.T, html string, fragments ...string) {
	t.Helper()
	for _, fragment := range fragments {
		if strings.Contains(html, fragment) {
			t.Errorf("preview unexpectedly contains %q", fragment)
		}
	}
}

func TestPreviewTicketTTL(t *testing.T) {
	f := startFixture(t, nil)
	f.request(t, http.MethodGet, issuePath, "", "", 401)
	f.request(t, http.MethodPost, issuePath, `{}`, "", 401)
	if len(f.cache.Keys()) != 0 {
		t.Fatal("an unauthorized request created a ticket")
	}
	link := f.mint(t, http.MethodGet, issuePath+"?lang=en&state=expired", "", "operator")
	if link.RawQuery != "lang=en" {
		t.Fatal("expected explicitly minted language in the URL")
	}
	key := ticketPrefix + strings.TrimPrefix(link.Path, renderPrefix)
	if f.cache.TTL(key) != ticketTTL {
		t.Fatal("new ticket has the wrong TTL")
	}
	raw, err := f.cache.Get(key)
	if err != nil || raw != `{"state":"expired","lang":"en"}` {
		t.Fatal("GET ticket was not stored in the old wire format")
	}
	has(t, f.page(t, link.RequestURI()), `<html lang="en"`, "Saved expired EN")
	has(t, f.page(t, link.Path+"?lang=ru"), `<html lang="ru"`, "Saved expired RU")
	f.cache.FastForward(899 * time.Second)
	f.page(t, link.RequestURI())
	f.cache.FastForward(time.Second)
	body, headers := f.request(t, http.MethodGet, link.RequestURI(), "", "", 404)
	if headers.Get("Cache-Control") != "no-store" || headers.Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("expired ticket response lost privacy headers")
	}
	has(t, body, "NOT_FOUND", "Preview link expired")
	lacks(t, body, "Saved expired")
}

func TestPreviewDraftAndLanguage(t *testing.T) {
	f := startFixture(t, nil)
	for _, tc := range []struct {
		body            string
		want, forbidden []string
	}{
		{`{}`, []string{`<html lang="en"`, "<title>Saved title</title>", `data-app="Happ"`}, []string{`data-app="Karing"`}},
		{`{"draft":{"subscriptionProfileTitle":"Draft <title>","subscriptionPageLocale":"ru","subscriptionPageApps":[]}}`,
			[]string{`<html lang="ru"`, "<title>Draft &lt;title&gt;</title>", `id="copy"`},
			[]string{`class="app-card`, "<title>Saved title</title>"}},
		{`{"draft":{"subscriptionProfileTitle":null,"subscriptionPageLocale":null,"subscriptionPageApps":null,"subscriptionDeadTexts":null}}`,
			[]string{`<html lang="ru"`, "<title>Panel brand</title>", `data-app="Happ"`, `data-app="Karing"`},
			[]string{"Saved title"}},
		{`{"draft":{"subscriptionPageApps":["happ","happ"]}}`,
			[]string{`data-app="Happ"`}, []string{`data-app="Karing"`}},
		{`{"state":"expired","lang":"en","draft":{"subscriptionDeadTexts":{"expired":{"en":"Draft expired <reason>","ru":"Другой язык"}}}}`,
			[]string{"Draft expired &lt;reason&gt;"}, []string{"Saved expired EN", "Другой язык"}},
		{`{"state":"expired","draft":{"subscriptionDeadTexts":null}}`,
			[]string{"Renew it to reconnect"}, []string{"Saved expired EN"}},
	} {
		link := f.mint(t, http.MethodPost, issuePath, tc.body, "operator")
		page := f.page(t, link.RequestURI())
		has(t, page, tc.want...)
		lacks(t, page, tc.forbidden...)
	}
	// An independent ticket still reads the saved settings.
	link := f.mint(t, http.MethodGet, issuePath+"?state=expired", "", "operator")
	has(t, f.page(t, link.RequestURI()), "Saved expired EN")
}

func TestPreviewStatesAndLegacyRedisPayload(t *testing.T) {
	f := startFixture(t, nil)
	for _, tc := range []struct{ state, marker string }{
		{"active", `id="copy"`}, {"expiring", `class="active-warning"`}, {"expired", "Saved expired EN"},
		{"limited", "200 of 200 GiB"}, {"disabled", "Disabled"},
	} {
		link := f.mint(t, http.MethodGet, issuePath+"?state="+tc.state, "", "operator")
		html := f.page(t, link.RequestURI())
		has(t, html, tc.marker, "https://subscription.example.test/connect/preview-token", "https://help.example.test/")
		lacks(t, html, "override.example.test", strings.TrimPrefix(link.Path, renderPrefix))
	}
	for _, raw := range []string{
		`{}`, `{"state":"active","lang":"en","draft":{"subscriptionPageApps":["happ"],"subscriptionProfileTitle":null}}`,
	} {
		id := uuid.NewString()
		key := ticketPrefix + id
		if err := f.cache.Set(key, raw); err != nil {
			t.Fatal("seed old ticket")
		}
		f.cache.SetTTL(key, ticketTTL)
		has(t, f.page(t, renderPrefix+id), `<html lang="en"`, `data-app="Happ"`)
	}
}

func TestPreviewRejectsInvalidInputWithoutMinting(t *testing.T) {
	f := startFixture(t, nil)
	for _, query := range []string{"?state=revoked", "?lang=de", "?lang=ru&lang=en", "?state="} {
		f.request(t, http.MethodGet, issuePath+query, "", "operator", 400)
	}
	for _, body := range []string{
		`null`, `[]`, `{"draft":null}`, `{"draft":{"brandName":"Not editable here"}}`,
		`{"draft":{"subscriptionPageLocale":"de"}}`, `{"draft":{"subscriptionPageApps":["invalid"]}}`,
		`{"draft":{"subscriptionProfileTitle":""}}`, `{"draft":{"subscriptionDeadTexts":{"expired":{"en":null}}}}`,
		`{"draft":{"subscriptionProfileTitle":"` + strings.Repeat("😀", 65) + `"}}`,
	} {
		f.request(t, http.MethodPost, issuePath, body, "operator", 400)
	}
	f.request(t, http.MethodGet, renderPrefix+"bad-token", "", "", 400)
	f.request(t, http.MethodGet, renderPrefix+uuid.NewString()+"?lang=de", "", "", 400)
	if len(f.cache.Keys()) != 0 {
		t.Fatal("invalid inputs minted tickets")
	}
}
