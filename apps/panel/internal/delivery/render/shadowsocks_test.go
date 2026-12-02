package render_test

import (
	"encoding/base64"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
)

func TestShadowsocksSIP002(t *testing.T) {
	const uuid = "10000000-0000-4000-8000-000000000001"
	// Fixed standard-base64 subscriber keys from the Fastify/node derivation.
	const short = "FvjwEeN8ZWpe0pstav1CIA=="
	const long = "FvjwEeN8ZWpe0pstav1CIItFMwzL4lH+tdy4Z8RZ5hc="
	for _, tc := range []struct{ method, psk, password string }{
		{"2022-blake3-aes-128-gcm", "demo", "demo:" + short},
		{"2022-blake3-aes-256-gcm", "demo", "demo:" + long},
		{"2022-blake3-chacha20-poly1305", "", long},
		{"aes-128-gcm", "ignored", long},
		{"aes-256-gcm", "", long},
		{"chacha20-ietf-poly1305", "", long},
	} {
		t.Run(tc.method, func(t *testing.T) {
			opts := render.ShadowsocksOptions{Method: tc.method, ServerPSK: tc.psk}
			info := base64.RawURLEncoding.EncodeToString([]byte(tc.method + ":" + tc.password))
			want := "ss://" + info + "@[2001:db8::1]:8443#%D0%A3%D0%B7%D0%B5%D0%BB%20%2F%20A"
			if opts.URI(uuid, "[2001:db8::1]", 8443, "Узел / A") != want {
				t.Fatal("SIP002 encoding or credential mismatch")
			}
		})
	}
}
