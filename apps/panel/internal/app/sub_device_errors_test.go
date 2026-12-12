package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

func TestAskDeviceErrors(t *testing.T) {
	base := devicePayload{UserID: uuid.New(), TokenHash: strings.Repeat("a", 64), HWID: "fixture", Family: "client"}
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"forbidden", 403, "", users.ErrHWIDUnauthorized},
		{"offline", 503, "", errDeviceOffline},
		{"invalid status", 418, "", errDeviceProtocol},
		{"invalid json", 200, "{}", errDeviceProtocol},
		{"oversized", 200, strings.Repeat("x", 1025), errDeviceProtocol},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			_, err := askDevice(context.Background(), srv.Client(), srv.URL, base)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error class=%v", err)
			}
		})
	}
	t.Run("cancel", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { time.Sleep(time.Second); w.WriteHeader(200) }))
		defer srv.Close()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := askDevice(ctx, srv.Client(), srv.URL, base)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error class=%v", err)
		}
	})
}
