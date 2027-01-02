// Package auth checks who is calling: the session and API tokens of the old
// backend, by the same secret, tables and revocation keys (01-target.md, rule 5).
// The separate operator listener can also issue and revoke admin sessions.
//
// This file holds the rules only: no store, no HTTP, no clock of its own.
package auth

import (
	"regexp"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

// Refusal codes of the check.
const (
	CodeInternal     = "INTERNAL_ERROR"
	CodeForbidden    = "FORBIDDEN"
	CodeUnauthorized = "UNAUTHORIZED"
	CodeUnavailable  = "AUTH_UNAVAILABLE"
)

// The old hook's refusals, word for word (auth.hook.ts).
func refuseInvalid() *kernel.Refusal {
	return kernel.Refuse(CodeUnauthorized, "Missing or invalid token")
}

func refuseSignedOut() *kernel.Refusal {
	return kernel.Refuse(CodeUnauthorized, "Signed out")
}

func refuseEnded() *kernel.Refusal {
	return kernel.Refuse(CodeUnauthorized, "Session ended by a password change")
}

func refuseNoAdmin() *kernel.Refusal {
	return kernel.Refuse(CodeUnauthorized, "Admin no longer exists")
}

// The TypeScript global error handler handles failed PostgreSQL lookups.
func refuseStoreError() *kernel.Refusal {
	return kernel.Refuse(CodeInternal, "Internal server error")
}

func refuseUnavailable() *kernel.Refusal {
	return kernel.Refuse(CodeUnavailable, "Session check unavailable, try again")
}

// SessionState mirrors auth/revoked-tokens.ts:40.
type SessionState int

const (
	SessionLive SessionState = iota
	SessionSignedOut
	SessionEnded
)

// Credentials are what a request brought.
type Credentials struct {
	// Authorization is the header's raw value; Cookie the session cookie's.
	Authorization string
	Cookie        string
}

var (
	apiTokenHeader = regexp.MustCompile(`^Bearer\s+(icp_[A-Za-z0-9_-]+)$`)
	bearerHeader   = regexp.MustCompile(`(?i)^Bearer\s`)
)

// apiToken gives the plaintext of an icp_ token, which is looked up before any JWT
// (auth.hook.ts:89-90).
func apiToken(c Credentials) (string, bool) {
	m := apiTokenHeader.FindStringSubmatch(c.Authorization)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// lookupToken is @fastify/jwt's order (index.js:297): a Bearer header is the token
// and a bad one does not fall back to the cookie; any other header does.
func lookupToken(c Credentials) (string, bool) {
	if c.Authorization != "" && bearerHeader.MatchString(c.Authorization) {
		parts := splitOnSpace(c.Authorization)
		if len(parts) != 2 {
			return "", false
		}
		return parts[1], true
	}
	if c.Cookie != "" {
		return c.Cookie, true
	}
	return "", false
}

func splitOnSpace(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

// sessionClaims says whether a verified token names a session: the subject is an
// admin id and there is a jti to revoke it by (auth.hook.ts:152, :159). It gives the
// issue time in ms, iatMs or else iat (:170).
func sessionClaims(c claims) (issuedMs float64, ok bool) {
	if _, isID := kernel.ParseID(c.Sub); !isID || c.JTI == "" {
		return 0, false
	}
	if c.HasIatMs {
		return c.IatMs, true
	}
	return c.Iat * 1000, true
}

// touchEvery is how rarely a token's last use is written (auth.hook.ts:93-102).
const touchEvery = 60 * time.Second

// needsTouch says whether a token's last use is old enough to write again.
func needsTouch(lastUsed time.Time, hasLast bool, now time.Time) bool {
	return !hasLast || now.Sub(lastUsed) > touchEvery
}

// tokenPrincipal is who a found API token acts for. The old hook gives every token
// the admin role (auth.hook.ts:104-111).
func tokenPrincipal(row TokenRow) kernel.Principal {
	return kernel.Principal{
		AdminID: row.AdminID,
		Role:    "admin",
		Token:   &kernel.TokenGrant{ID: row.ID, Name: row.Name, Scopes: row.Scopes, Operations: row.Operations},
	}
}
