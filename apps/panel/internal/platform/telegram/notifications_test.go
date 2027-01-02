package telegram_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/telegram"
)

func TestReceiverFailureAndRedirectDoNotExposeTelegramSecrets(t *testing.T) {
	const token = "fixture-bot-token"
	const chat = "fixture-chat-id"
	const text = "fixture-notification-body"
	const receiverBody = "fixture-private-receiver-body"
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("bot request followed a redirect") }))
	defer other.Close()
	for _, status := range []int{400, 307} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", other.URL)
			w.WriteHeader(status)
			_, _ = io.WriteString(w, receiverBody)
		}))
		var log safeLog
		sender := telegram.NewAt(server.URL, token, chat, slog.New(slog.NewTextHandler(&log, nil)))
		err := sender.Send(t.Context(), text)
		if err == nil {
			server.Close()
			t.Fatal("expected a failed attempt")
		}
		sender.Alert(text)
		deadline := time.Now().Add(3 * time.Second)
		for log.String() == "" && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		server.Close()
		if log.String() == "" {
			t.Fatal("expected a logged failure")
		}
		for _, marker := range []string{token, chat, text, receiverBody, server.URL} {
			if strings.Contains(err.Error()+log.String(), marker) {
				t.Fatal("private value in failure report")
			}
		}
	}
}
