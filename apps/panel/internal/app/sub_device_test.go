package app

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAskDeviceRejectsMalformedCounters(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want bool
	}{
		{name: "missing active", body: `{"status":"allowed","limit":1}`, want: true},
		{name: "null active", body: `{"status":"allowed","active":null,"limit":1}`, want: true},
		{name: "negative active", body: `{"status":"allowed","active":-1,"limit":1}`, want: true},
		{name: "negative limit", body: `{"status":"allowed","active":1,"limit":-1}`, want: true},
		{name: "denied without limit", body: `{"status":"denied","active":1,"limit":null}`, want: true},
		{name: "unlimited allowed", body: `{"status":"allowed","active":0,"limit":null}`, want: false},
		{name: "disabled nonzero", body: `{"status":"disabled","active":1,"limit":5}`, want: true},
		{name: "disabled zero", body: `{"status":"disabled","active":0,"limit":5}`, want: false},
		{name: "active can exceed lowered limit", body: `{"status":"allowed","active":5,"limit":1}`, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			got, err := askDevice(t.Context(), srv.Client(), srv.URL, devicePayload{TokenHash: strings.Repeat("a", 64)})
			if tc.want {
				if !errors.Is(err, errDeviceProtocol) {
					t.Fatalf("error=%v, want protocol refusal", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Status == "" {
				t.Fatal("missing accepted status")
			}
		})
	}
}
