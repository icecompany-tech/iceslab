package kernel

import (
	"context"
	"slices"
)

type actingPrincipalKey struct{}

// WithPrincipal pins the authenticated actor for operations that write audit entries.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, actingPrincipalKey{}, p)
}

func ActingPrincipal(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(actingPrincipalKey{}).(Principal)
	return p, ok
}

type restrictedReplyKey struct{}

// WithRestrictedReply marks a request for which scope-specific response filters apply.
func WithRestrictedReply(ctx context.Context) context.Context {
	return context.WithValue(ctx, restrictedReplyKey{}, true)
}

// RestrictedReply reports whether endpoint-specific secret filtering applies.
func RestrictedReply(ctx context.Context) bool {
	return ctx.Value(restrictedReplyKey{}) == true
}

// Principal is who a request acts for: an admin's session or an API token.
type Principal struct {
	// AdminID is empty for a legacy API token with no issuing admin.
	AdminID    string
	AdminLabel string
	Role       string
	// Token is set when the request came with an API token.
	Token *TokenGrant
}

// TokenGrant is an API token's identity and rights.
type TokenGrant struct {
	ID     string
	Name   string
	Scopes []string
	// Operations is nil for legacy resource scopes. A non-nil empty list grants no operations.
	Operations []string
}

// Allows checks the resource scope only. HTTP callers must also enforce the
// token's operation selection against the registered route.
func (p Principal) Allows(scope string) bool {
	if p.Token == nil || len(p.Token.Scopes) == 0 || slices.Contains(p.Token.Scopes, "*") {
		return true
	}
	return slices.Contains(p.Token.Scopes, scope)
}

// Refusal is a rule saying no, in a code and in words (P2, codex rule 19). It is set
// in the aggregate or the service and turned into an HTTP status only in http.go.
type Refusal struct {
	Code    string
	Message string
	// Fields carries what the refusal names: the squads that would be left without
	// a host, the field that is wrong. Nil when there is nothing to name.
	Fields map[string]any
}

// Refuse makes a refusal.
func Refuse(code, message string) *Refusal {
	return &Refusal{Code: code, Message: message}
}

func (r *Refusal) Error() string { return r.Code + ": " + r.Message }
