package app

import (
	"fmt"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/gate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/views/dashboard"
)

// authenticatedReads applies the same route policy as the write stand.
func authenticatedReads(api huma.API, caller verifier) *huma.Group {
	return authenticatedRoutes(api, caller, nil)
}

// Fastify authenticates in onRequest, parses the HTTP body, then checks scopes
// in preHandler before validating the route's fields.
func authenticatedRoutes(api huma.API, caller verifier, parseBody func(huma.Context, func(huma.Context))) *huma.Group {
	return authenticatedGroup(api, caller, parseBody, allowAPITokens)
}

func authenticatedSessionRoutes(api huma.API, caller verifier) *huma.Group {
	return authenticatedGroup(api, caller, nil, deviceInventorySession)
}

type sessionPolicy uint8

const (
	allowAPITokens sessionPolicy = iota
	deviceInventorySession
	auditLogSession
	observationSession
	templateHistorySession
	tokenManagementSession
	coreReleaseAdmin
	coreReleaseSession
)

// Match registered templates, never user-provided path prefixes. Exports,
// credential reads, API tokens and mutations retain the original IP budget.
func operatorList(path string) bool {
	switch path {
	case "/api/dashboard/overview", "/api/nodes", "/api/regions", "/api/hosts",
		"/api/users", "/api/profiles", "/api/squads", "/api/bindings", "/api/cascades",
		"/api/named-outbounds", "/api/route-policies", "/api/node-policies", "/api/routing-presets":
		return true
	default:
		return false
	}
}

func authenticatedGroup(api huma.API, caller verifier, parseBody func(huma.Context, func(huma.Context)), policy sessionPolicy) *huma.Group {
	reads := huma.NewGroup(api)
	reads.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		req, w := humago.Unwrap(ctx)
		if policy == tokenManagementSession {
			w.Header().Set("Cache-Control", "no-store")
		}
		if caller == nil {
			refusal := kernel.Refuse(auth.CodeUnavailable, "Session check unavailable, try again")
			httpjson.Write(w, auth.StatusOf(refusal), refusalError{refusal})
			return
		}
		principal, refusal := caller.Verify(req.Context(), auth.CredentialsOf(req))
		if refusal != nil {
			httpjson.Write(w, auth.StatusOf(refusal), refusalError{refusal})
			return
		}
		if (policy == coreReleaseAdmin || policy == coreReleaseSession) && (principal.Token != nil || (policy == coreReleaseAdmin && principal.Role != "admin")) {
			httpjson.Write(w, 403, map[string]string{"error": "ADMIN_SESSION_REQUIRED"})
			return
		}
		if policy == tokenManagementSession && principal.Token != nil {
			httpjson.Write(w, 403, map[string]string{"error": "FORBIDDEN", "message": "API tokens cannot manage other API tokens, log in as admin"})
			return
		}
		if policy == observationSession || policy == templateHistorySession {
			w.Header().Set("Cache-Control", "no-store")
			if principal.Token != nil {
				code := "OPERATOR_SESSION_REQUIRED"
				if policy == templateHistorySession {
					code = "TEMPLATE_HISTORY_ADMIN_ONLY"
				}
				httpjson.Write(w, 403, map[string]string{"error": code})
				return
			}
		}
		if policy == auditLogSession && principal.Token != nil {
			httpjson.Write(w, 403, map[string]string{"error": "AUDIT_ADMIN_ONLY", "message": "The audit log is read by an admin session, not by an API token"})
			return
		}
		if principal.Token == nil && operatorList(ctx.Operation().Path) {
			if !gate.CountOperatorRead(w, req, principal.AdminID) {
				return
			}
		} else if !gate.CountRoute(w, req) {
			return
		}
		authorize := func(ctx huma.Context) {
			template := strings.ReplaceAll(strings.ReplaceAll(ctx.Operation().Path, "{", ":"), "}", "")
			if invalid := dashboard.ValidatePeriodQuery(template, req.URL.RawQuery); invalid != nil {
				httpjson.Write(w, invalid.Status, invalid.Body)
				return
			}
			restricted, refusal := auth.AuthorizeRoute(principal, req.Method, template)
			if refusal != nil {
				httpjson.Write(w, auth.StatusOf(refusal), refusalError{refusal})
				return
			}
			if policy == deviceInventorySession && principal.Token != nil {
				httpjson.Write(w, 403, map[string]string{"error": "ADMIN_ONLY"})
				return
			}
			if template == "/api/dashboard/overview" && principal.Token != nil && principal.Allows("monitor:read") && !principal.Allows("dashboard:read") {
				ctx = huma.WithContext(ctx, kernel.WithMonitoringOverview(ctx.Context()))
			}
			ctx = huma.WithContext(ctx, kernel.WithPrincipal(ctx.Context(), principal))
			if restricted {
				ctx = huma.WithContext(ctx, kernel.WithRestrictedReply(ctx.Context()))
			}
			next(ctx)
		}
		if parseBody == nil {
			authorize(ctx)
			return
		}
		parseBody(ctx, authorize)
	})
	reads.UseTransformer(func(ctx huma.Context, status string, body any) (any, error) {
		if status == "500" {
			ctx.SetHeader("Content-Type", "application/json; charset=utf-8")
			return map[string]string{"error": "INTERNAL_ERROR", "message": "Internal server error"}, nil
		}
		if !kernel.RestrictedReply(ctx.Context()) {
			return body, nil
		}
		filtered, err := auth.RedactReply(body)
		if err != nil {
			return nil, fmt.Errorf("serialize protected read: %w", err)
		}
		return filtered, nil
	})
	return reads
}

func publicOperatorRoutes(api huma.API) *huma.Group {
	group := huma.NewGroup(api)
	group.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		r, w := humago.Unwrap(ctx)
		if gate.CountRoute(w, r) {
			next(ctx)
		}
	})
	return group
}
