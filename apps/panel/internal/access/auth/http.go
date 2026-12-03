package auth

import (
	"net/http"
	"net/url"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

// StatusOf is the HTTP status of the check's refusal (codex, rule 19: only here).
func StatusOf(r *kernel.Refusal) int {
	if r.Code == CodeUnavailable {
		return http.StatusServiceUnavailable
	}
	return http.StatusUnauthorized
}

// sessionCookie is the old backend's cookie (app.ts:299).
const sessionCookie = "iceslab_auth"

// CredentialsOf reads what a request brought.
func CredentialsOf(r *http.Request) Credentials {
	c := Credentials{Authorization: r.Header.Get("Authorization")}
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		c.Cookie = cookie.Value
		// @fastify/cookie decodes values; a JWT has nothing to decode, but a
		// cookie that does not decode is the old backend's to refuse the same way.
		if decoded, err := url.PathUnescape(cookie.Value); err == nil {
			c.Cookie = decoded
		}
	}
	return c
}
