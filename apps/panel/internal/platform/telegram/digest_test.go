package telegram

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDigestAcknowledgement(t *testing.T) {
	for _, tc := range []struct {
		name           string
		status         int
		response, want string
	}{
		{"accepted", 200, `{"ok":true,"result":{"message_id":17,"text":"private-response"}}`, "confirmed"},
		{"explicit refusal", 429, `{"ok":false,"error_code":429,"description":"private-reason"}`, "retry"},
		{"no content", 204, "", "unknown"},
		{"missing receipt", 200, `{"ok":true}`, "unknown"},
		{"zero id", 200, `{"ok":true,"result":{"message_id":0}}`, "unknown"},
		{"negative id", 200, `{"ok":true,"result":{"message_id":-1}}`, "unknown"},
		{"mixed", 400, `{"ok":false,"error_code":400,"result":{"message_id":12}}`, "unknown"},
		{"duplicate", 400, `{"ok":true,"ok":false,"error_code":400}`, "unknown"},
		{"mismatch", 429, `{"ok":false,"error_code":403}`, "unknown"},
		{"empty refusal", 400, `{}`, "unknown"},
		{"unavailable", 503, `{"ok":false,"error_code":503}`, "unknown"},
		{"redirect", 307, `{}`, "unknown"},
		{"trailing", 200, `{"ok":true,"result":{"message_id":2}}{}`, "unknown"},
		{"oversize", 200, `{"ok":true,"result":{"message_id":2}}` + strings.Repeat(" ", 128<<10), "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if tc.status == 307 {
					w.Header().Set("Location", "/another")
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.response)
			}))
			defer srv.Close()
			sender := NewAt(srv.URL, "private-token", "private-recipient", slog.Default())
			err := sender.SendDigest(t.Context(), "private-body")
			got := "confirmed"
			if errors.Is(err, ErrDeliveryUnknown) {
				got = "unknown"
			} else if err != nil {
				got = "retry"
			}
			if got != tc.want || calls.Load() != 1 || (err != nil && strings.Contains(err.Error(), "private-")) {
				t.Fatalf("delivery result %s, calls %d", got, calls.Load())
			}
		})
	}
}
