package auth

import (
	"slices"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

type operationClass uint8

const (
	unselectable operationClass = iota
	standard
	monitoring
)

// The operation catalogue preserves the order shown by the operator UI.
var monitoringOperations = []string{
	"GET /api/dashboard/overview",
	"GET /api/dashboard/traffic-series",
	"GET /api/dashboard/http-stats",
	"GET /api/system/version",
}

var selectedOperations = append(slices.Clone(monitoringOperations),
	"GET /api/users/tags",
	"GET /api/users/:id/usage",
	"GET /api/users/:id/delivery",
	"GET /api/users/:userId/hwid-devices",
	"DELETE /api/users/:id",
	"DELETE /api/hwid-devices/:id",
	"GET /api/squads",
	"GET /api/squads/:id",
	"POST /api/squads",
	"PUT /api/squads/reorder",
	"PUT /api/squads/:id",
	"DELETE /api/squads/:id",
	"GET /api/nodes",
	"GET /api/nodes/:id",
	"GET /api/nodes/:id/sync-status",
	"GET /api/nodes/:id/policy-drawing",
	"GET /api/nodes/:id/exposure",
	"PUT /api/nodes/:id",
	"DELETE /api/nodes/:id",
	"GET /api/profiles/:id/key-impact",
	"GET /api/profiles/:id/formats",
	"DELETE /api/profiles/:id",
	"GET /api/bindings/next-free-port",
	"DELETE /api/bindings/:id",
	"GET /api/hosts/:id/freshness",
	"PUT /api/hosts/reorder",
	"DELETE /api/hosts/:id",
	"GET /api/cascades/:id/status",
	"DELETE /api/cascades/:id",
	"GET /api/srr",
	"POST /api/srr",
	"PUT /api/srr/reorder",
	"PUT /api/srr/:id",
	"DELETE /api/srr/:id",
	"DELETE /api/subscription-templates/:id",
	"GET /api/node-policies",
	"GET /api/node-policies/:id",
	"DELETE /api/node-policies/:id",
	"GET /api/route-policies",
	"DELETE /api/route-policies/:id",
	"GET /api/routing-presets",
	"DELETE /api/routing-presets/:id",
	"DELETE /api/named-outbounds/:id",
	"GET /api/geo-sets/:id/tags",
	"DELETE /api/geo-sets/:id",
	"DELETE /api/rule-sets/:id",
	"GET /api/regions",
	"POST /api/regions",
	"PUT /api/regions/:id",
	"DELETE /api/regions/:id",
	"DELETE /api/recipes/mine/:id",
	"GET /api/queues",
	"GET /api/queues/:name/jobs",
)

var operationClasses = func() map[string]operationClass {
	classes := make(map[string]operationClass, len(selectedOperations))
	for _, id := range selectedOperations {
		classes[id] = standard
	}
	for _, id := range monitoringOperations {
		classes[id] = monitoring
	}
	return classes
}()

func classifyOperation(operation string) operationClass { return operationClasses[operation] }

// SelectableOperations returns the ordered catalogue and its monitoring preset.
func SelectableOperations() (selected, monitor []string) {
	return slices.Clone(selectedOperations), slices.Clone(monitoringOperations)
}

// OperationScope is the scope required by one selectable method and path.
func OperationScope(id string) string {
	if classifyOperation(id) == unselectable {
		return ""
	}
	method, path, _ := strings.Cut(id, " ")
	return requiredScope(path, method == "GET" || method == "HEAD")
}

// AuthorizeRoute checks the authenticated principal against a registered route.
// template is the canonical Fastify template supplied by the route registration.
// Session-only endpoints enforce their own refusal before this scope check.
// On success, redact says whether the response must omit server secrets.
func AuthorizeRoute(p kernel.Principal, method, template string) (redact bool, refusal *kernel.Refusal) {
	token := p.Token
	if token == nil {
		return false, nil
	}
	if token.Operations != nil {
		operation := method + " " + template
		if classifyOperation(operation) == unselectable || !slices.Contains(token.Operations, operation) {
			return false, kernel.Refuse(CodeForbidden, "Operation is outside this API token\u2019s selection")
		}
	}
	if len(token.Scopes) == 0 || slices.Contains(token.Scopes, "*") {
		return token.Operations != nil, nil
	}

	read := method == "GET" || method == "HEAD"
	if read && p.Allows("monitor:read") && classifyOperation("GET "+template) == monitoring {
		return true, nil
	}
	scope := requiredScope(template, read)
	if scope == "" {
		return false, kernel.Refuse(CodeForbidden, "API token scope does not grant access to this route")
	}
	if !p.Allows(scope) {
		return false, kernel.Refuse(CodeForbidden, "API token is missing the required scope ("+scope+") for this route")
	}
	return true, nil
}

func requiredScope(template string, read bool) string {
	if read && template == "/api/users/:id/endpoints" {
		return "sub:read"
	}
	if template == "/api/nodes/:id/chain-secret" {
		return "nodes:write"
	}
	path, ok := strings.CutPrefix(template, "/api/")
	if !ok {
		return ""
	}
	resource, _, _ := strings.Cut(path, "/")
	if resource == "" {
		return ""
	}
	if read {
		return resource + ":read"
	}
	return resource + ":write"
}
