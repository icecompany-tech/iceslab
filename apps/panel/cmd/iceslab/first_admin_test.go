package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestFirstAdminLocalOnly(t *testing.T) {
	const secret = "synthetic value with spaces "
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != "POST" || r.URL.RequestURI() != "/api/auth/register" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("unexpected request")
		}
		var body map[string]string
		if json.NewDecoder(r.Body).Decode(&body) != nil || body["password"] != secret || len(body) != 2 {
			t.Error("wrong registration payload")
		}
		switch body["username"] {
		case "owner":
			w.WriteHeader(http.StatusCreated)
		case "existing":
			http.Error(w, secret, http.StatusForbidden)
		case "redirect":
			http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
		default:
			t.Error("unexpected request destination")
		}
	}))
	defer server.Close()
	addr := server.Listener.Addr().String()
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	for _, bad := range []string{"localhost:3181", "0.0.0.0:3181", "192.0.2.1:3181", "127.0.0.1:0", "127.0.0.1:80/path"} {
		if firstAdmin(t.Context(), bad, "owner", strings.NewReader(secret)) == nil {
			t.Fatal("accepted non-loopback or invalid target")
		}
	}
	for _, bad := range []string{"short", secret + "\nsecond", strings.Repeat("a", 129), string([]byte{0xff})} {
		if firstAdmin(t.Context(), addr, "owner", strings.NewReader(bad)) == nil {
			t.Fatal("accepted invalid input")
		}
	}
	if err := firstAdmin(t.Context(), addr, "owner", strings.NewReader(secret+"\r\n")); err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{"redirect", "existing"} {
		err := firstAdmin(t.Context(), addr, user, strings.NewReader(secret))
		if err == nil || strings.Contains(err.Error(), secret) {
			t.Fatal("unsafe or missing refusal")
		}
	}
	if requests.Load() != 3 {
		t.Fatal("unexpected request count")
	}
}
