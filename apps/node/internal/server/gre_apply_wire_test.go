package server

import (
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestGREApplyBindsDigestToPanelBytes(t *testing.T) {
	const body = `{"inbounds":[], "chain":{"engine":"singbox","config":{},"socks":[],"greTunnels":[{}]}}`
	for _, tc := range []struct {
		name string
		body string
		code int
	}{
		{"panel request", body, http.StatusOK},
		{"trailing whitespace signed as sent", body + "\n", http.StatusOK},
		{"trailing object", body + `{}`, http.StatusBadRequest},
		{"oversized remainder", body + strings.Repeat(" ", maxRequestBodyBytes), http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, "/applyInbounds", strings.NewReader(tc.body))
			var req dto.ApplyInboundsRequest
			decoded, err := decodeGREApplyBody(w, r, &req)
			if w.Code != tc.code || (tc.code == http.StatusOK) != (err == nil) {
				t.Fatalf("decode status %d error %t", w.Code, err != nil)
			}
			digest, ok := decoded.Context().Value(greApplyDigestKey{}).([sha256.Size]byte)
			if (tc.code == http.StatusOK) != ok || ok && digest != sha256.Sum256([]byte(tc.body)) {
				t.Fatal("GRE admission digest disagrees with request bytes")
			}
		})
	}
}
