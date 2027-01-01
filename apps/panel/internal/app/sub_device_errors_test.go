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
		name        string
		status      int
		body        string
		want        error
		wantTouched bool
	}{
		{"forbidden", 403, "", users.ErrHWIDUnauthorized, false},
		{"offline", 503, "", errDeviceOffline, false},
		{"invalid status", 418, "", errDeviceProtocol, false},
		{"invalid json", 200, "{}", errDeviceProtocol, false},
		{"old response without touched", 200, `{"status":"allowed","active":1,"limit":1}`, nil, false},
		{"touched false", 200, `{"status":"allowed","active":1,"limit":1,"touched":false}`, nil, false},
		{"touched true", 200, `{"status":"allowed","active":1,"limit":1,"touched":true}`, nil, true},
		{"touched null", 200, `{"status":"allowed","active":1,"limit":1,"touched":null}`, errDeviceProtocol, false},
		{"touched wrong type", 200, `{"status":"allowed","active":1,"limit":1,"touched":"yes"}`, errDeviceProtocol, false},
		{"denied touched true", 200, `{"status":"denied","active":1,"limit":1,"touched":true}`, errDeviceProtocol, false},
		{"disabled touched true", 200, `{"status":"disabled","active":0,"limit":1,"touched":true}`, errDeviceProtocol, false},
		{"oversized", 200, strings.Repeat("x", 1025), errDeviceProtocol, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			got, err := askDevice(context.Background(), srv.Client(), srv.URL, base)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error class=%v", err)
			}
			if got.Touched != tc.wantTouched {
				t.Fatalf("touched=%v, want %v", got.Touched, tc.wantTouched)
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
