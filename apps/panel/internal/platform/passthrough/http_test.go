package passthrough_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/passthrough"
)

type seen struct {
	URI     string
	Host    string
	Method  string
	Header  http.Header
	BodyLen int
}

func stand(t *testing.T, answer http.HandlerFunc) (*httptest.Server, *seen) {
	t.Helper()
	got := &seen{}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		*got = seen{r.RequestURI, r.Host, r.Method, r.Header.Clone(), len(body)}
		answer(w, r)
	}))
	t.Cleanup(backend.Close)
	u, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	h := passthrough.New(u, func(*http.Request) string { return "203.0.113.9" }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	edge := httptest.NewServer(h)
	t.Cleanup(edge.Close)
	return edge, got
}

func TestTheRequestGoesThroughUnchangedButForTheClient(t *testing.T) {
	edge, got := stand(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Set-Cookie", "iceslab_auth=x; HttpOnly")
		w.Header().Add("X-Custom", "a")
		w.Header().Add("X-Custom", "b")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("hello"))
	})
	req, _ := http.NewRequest(http.MethodPost, edge.URL+"/api/a%2Fb//c/../d?x=1;y=2&z=%20", strings.NewReader("body"))
	req.Host = "panel.example.com"
	req.Header.Set("X-Forwarded-For", "8.8.8.8, 203.0.113.9, 10.0.0.1")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "panel.example.com")
	req.Header.Set("Authorization", "Bearer abc")
	req.Header.Set("Cookie", "iceslab_auth=tok")
	req.Header.Set("CF-IPCountry", "RU")
	res, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)

	if got.URI != "/api/a%2Fb//c/../d?x=1;y=2&z=%20" {
		t.Errorf("path changed on the way: %q", got.URI)
	}
	if got.Host != "panel.example.com" || got.Method != http.MethodPost || got.BodyLen != 4 {
		t.Errorf("%+v", got)
	}
	if xff := got.Header.Values("X-Forwarded-For"); len(xff) != 1 || xff[0] != "203.0.113.9" {
		t.Errorf("X-Forwarded-For = %v: the old backend must see one address, the one the edge decided", xff)
	}
	for name, want := range map[string]string{
		"X-Forwarded-Proto": "https", "X-Forwarded-Host": "panel.example.com", "Authorization": "Bearer abc",
		"Cookie": "iceslab_auth=tok", "Cf-Ipcountry": "RU",
	} {
		if got.Header.Get(name) != want {
			t.Errorf("%s = %q", name, got.Header.Get(name))
		}
	}
	if res.StatusCode != http.StatusCreated || string(body) != "hello" {
		t.Errorf("%d %s", res.StatusCode, body)
	}
	if res.Header.Get("Set-Cookie") != "iceslab_auth=x; HttpOnly" || len(res.Header.Values("X-Custom")) != 2 {
		t.Errorf("%v", res.Header)
	}
}

func TestACompressedAnswerStaysAsTheBackendSentIt(t *testing.T) {
	edge, got := stand(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write([]byte("not really gzip"))
	})
	req, _ := http.NewRequest(http.MethodGet, edge.URL+"/x", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	res, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.Header.Get("Content-Encoding") != "gzip" || string(body) != "not really gzip" {
		t.Errorf("%v %s", res.Header, body)
	}
	if got.Header.Get("Accept-Encoding") != "gzip" {
		t.Errorf("Accept-Encoding = %q", got.Header.Get("Accept-Encoding"))
	}
}

func TestNoAcceptEncodingIsAddedOnTheWay(t *testing.T) {
	edge, got := stand(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	tr := &http.Transport{DisableCompression: true}
	res, err := tr.RoundTrip(mustGet(t, edge.URL+"/x"))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if v := got.Header.Get("Accept-Encoding"); v != "" {
		t.Errorf("Accept-Encoding = %q", v)
	}
}

func TestAnUploadPassesWhole(t *testing.T) {
	edge, got := stand(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	const size = 8 << 20
	res, err := http.Post(edge.URL+"/api/geo-sets/upload", "application/octet-stream", bytes.NewReader(make([]byte, size)))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if got.BodyLen != size {
		t.Fatalf("%d bytes reached the backend, want %d", got.BodyLen, size)
	}
}

func TestTheBackendAwaySaysSoWithoutTheURL(t *testing.T) {
	var log bytes.Buffer
	u, _ := url.Parse("http://127.0.0.1:1")
	h := passthrough.New(u, func(*http.Request) string { return "203.0.113.9" }, slog.New(slog.NewTextHandler(&log, nil)))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/sub/secret-token", nil))
	if w.Code != http.StatusBadGateway {
		t.Fatalf("%d", w.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body["error"] != "PANEL_UNAVAILABLE" {
		t.Fatalf("%s", w.Body)
	}
	if strings.Contains(log.String(), "secret-token") || strings.Contains(w.Body.String(), "secret-token") {
		t.Fatalf("the token got out:\n%s", log.String())
	}
}

func mustGet(t *testing.T, u string) *http.Request {
	t.Helper()
	r, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
