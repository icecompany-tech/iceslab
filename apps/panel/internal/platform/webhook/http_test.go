package webhook_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/webhook"
)

func TestSignedUserEditMatchesFastifyWire(t *testing.T) {
	const id = "1674b025-88a6-4e10-981d-7af1987dee05"
	const wantBody = `{"event":"user.updated","timestamp":1700000000123,"data":{"userId":"1674b025-88a6-4e10-981d-7af1987dee05","changes":["status","expireAt"]}}`
	// Fixed output of createHmac('sha256', secret).update(timestamp + '.' + body).digest('hex').
	const signature = "851acb62f3f07b6f6fe85ace949baa28c15bfd9457744298fd91b3e07ada580f"
	for _, secret := range []string{"fixture-secret", ""} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if err != nil || string(body) != wantBody {
				t.Errorf("unexpected body %q, %v", body, err)
			}
			if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("X-Iceslab-Event") != "user.updated" || r.Header.Get("X-Iceslab-Timestamp") != "1700000000123" {
				t.Error("incorrect event headers")
			}
			if secret == "" && r.Header.Get("X-Iceslab-Signature") != "" || secret != "" && r.Header.Get("X-Iceslab-Signature") != signature {
				t.Error("incorrect signature")
			}
			w.WriteHeader(http.StatusNoContent)
		}))
		sender := webhook.New([]string{server.URL}, secret)
		data := struct {
			UserID  string   `json:"userId"`
			Changes []string `json:"changes"`
		}{id, []string{"status", "expireAt"}}
		err := sender.Send(t.Context(), webhook.DestinationID(server.URL), "user.updated", time.UnixMilli(1700000000123), data)
		server.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestTargetsAndFailureDetailsStayPrivate(t *testing.T) {
	const marker = "private-fixture"
	unlisted := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("request escaped configured destination") }))
	defer unlisted.Close()
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("redirect") == "yes" {
			http.Redirect(w, r, unlisted.URL, http.StatusTemporaryRedirect)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, marker)
	}))
	defer receiver.Close()
	configured := receiver.URL + "/" + marker
	redirect := configured + "?redirect=yes"
	bad := "http://user:" + marker + "@host.invalid/"
	sender := webhook.New([]string{configured, redirect, bad}, marker)
	for _, tc := range []struct{ url, want string }{{configured, "webhook returned HTTP 500"}, {redirect, "webhook returned HTTP 307"}, {bad, "invalid webhook destination"}, {unlisted.URL, "webhook destination removed"}} {
		err := sender.Send(t.Context(), webhook.DestinationID(tc.url), "user.updated", time.Unix(1, 0), nil)
		if err == nil || err.Error() != tc.want {
			t.Fatalf("wanted %q, got %v", tc.want, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := sender.Send(ctx, webhook.DestinationID(configured), "user.updated", time.Unix(1, 0), nil)
	if err == nil || strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), receiver.URL) {
		t.Fatal("unsafe transport failure")
	}
}
