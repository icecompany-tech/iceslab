package app

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
)

// addManualOperations documents handlers mounted directly on the mux. Match
// their method and path against the real registration, without serving requests.
func addManualOperations(doc map[string]any) error {
	type object = map[string]any
	paths, ok := doc["paths"].(object)
	if !ok {
		return fmt.Errorf("operator document has no paths")
	}
	components, ok := doc["components"].(object)
	if !ok {
		return fmt.Errorf("operator document has no components")
	}
	schemes, ok := components["securitySchemes"].(object)
	if !ok {
		schemes = object{}
		components["securitySchemes"] = schemes
	}
	schemes["OperatorCookie"] = object{"type": "apiKey", "in": "cookie", "name": "iceslab_auth"}
	schemes["OperatorBearer"] = object{"type": "http", "scheme": "bearer"}
	schemes["HeartbeatBearer"] = object{"type": "http", "scheme": "bearer"}
	text := object{"type": "string"}
	password := object{"type": "string", "format": "password", "writeOnly": true}
	code := object{"type": "string", "pattern": "^[0-9]{6}$", "writeOnly": true}
	flag := object{"type": "boolean"}
	fields := func(props object, keys ...string) object {
		out := object{"type": "object", "properties": props}
		if len(keys) > 0 {
			out["required"] = keys
		}
		return out
	}
	jsonBody := func(schema object) object { return object{"application/json": object{"schema": schema}} }
	admin := fields(object{"id": object{"type": "string", "format": "uuid"}, "username": text, "role": text, "createdAt": text, "updatedAt": text, "lastSuccessfulLoginAt": object{"type": []string{"string", "null"}}}, "id", "username", "role", "createdAt", "updatedAt")
	enabled := fields(object{"enabled": flag}, "enabled")
	toggle := fields(object{"code": code}, "code")
	toggled := fields(object{"ok": flag, "enabled": flag}, "ok", "enabled")
	type operation struct {
		id, status    string
		input, output object
		protected     bool
	}
	ops := map[string]operation{
		"GET /api/auth/status":       {"operatorAuthStatus", "200", nil, fields(object{"authentication": fields(object{"password": enabled}, "password"), "registration": enabled, "panel": fields(object{"publicUrl": text, "subscriptionPathPrefix": text}, "publicUrl", "subscriptionPathPrefix")}, "authentication", "registration", "panel"), false},
		"POST /api/auth/login":       {"operatorLogin", "200", fields(object{"username": text, "password": password, "totpCode": code}, "username", "password"), fields(object{"admin": admin, "token": text}, "admin", "token"), false},
		"POST /api/auth/logout":      {"operatorLogout", "204", nil, nil, false},
		"GET /api/auth/me":           {"operatorIdentity", "200", nil, admin, true},
		"POST /api/auth/register":    {"operatorRegister", "201", fields(object{"username": text, "password": password}, "username", "password"), admin, false},
		"PUT /api/auth/password":     {"operatorChangePassword", "204", fields(object{"currentPassword": password, "newPassword": password, "totpCode": code}, "currentPassword", "newPassword"), nil, true},
		"GET /api/auth/2fa/status":   {"operatorTotpStatus", "200", nil, enabled, true},
		"POST /api/auth/2fa/setup":   {"operatorTotpSetup", "200", nil, fields(object{"secret": text, "uri": text, "qr": text}, "secret", "uri", "qr"), true},
		"POST /api/auth/2fa/enable":  {"operatorTotpEnable", "200", toggle, toggled, true},
		"POST /api/auth/2fa/disable": {"operatorTotpDisable", "200", toggle, toggled, true},
		"GET " + heartbeatRoute:      {"agentHeartbeatStatus", "200", nil, fields(object{"status": object{"type": "string", "enum": []string{"active", "disabled"}}}, "status"), false},
		"GET " + bootstrapRoute:      {"redeemBootstrapTicket", "200", nil, nil, false},
	}
	patterns := new(auth.Sessions).Register(http.NewServeMux(), auth.SessionHTTPOptions{})
	patterns = append(patterns, "GET "+heartbeatRoute, "GET "+bootstrapRoute)
	for _, pattern := range patterns {
		spec, ok := ops[pattern]
		if !ok {
			return fmt.Errorf("missing manual operation for %s", pattern)
		}
		delete(ops, pattern)
		method, path, _ := strings.Cut(pattern, " ")
		if _, exists := paths[path]; exists {
			return fmt.Errorf("duplicate manual path %s", path)
		}
		success := object{"description": "Success"}
		if spec.output != nil {
			success["content"] = jsonBody(spec.output)
		}
		responses := object{spec.status: success, "default": object{"description": "Request refused or unavailable"}}
		op := object{"operationId": spec.id, "responses": responses}
		if spec.input != nil {
			op["requestBody"] = object{"required": true, "content": jsonBody(spec.input)}
		}
		if spec.protected {
			if path != "/api/auth/me" {
				op["description"] = "Requires an interactive operator session via cookie or bearer JWT. API tokens are rejected."
			}
			op["security"] = []object{{"OperatorCookie": []string{}}, {"OperatorBearer": []string{}}}
		}
		switch path {
		case bootstrapRoute:
			op["parameters"] = []object{{"in": "path", "name": "token", "required": true, "schema": object{"type": "string", "pattern": "^bs_[A-Za-z0-9_-]+$", "maxLength": 64}}}
			success["content"] = object{"text/plain": object{"schema": text}}
			responses["410"] = object{"description": "Ticket expired or already consumed"}
		case heartbeatRoute:
			op["security"] = []object{{"HeartbeatBearer": []string{}}}
			op["parameters"] = []object{{"in": "header", "name": "X-Agent-Start-Time", "schema": text}}
			responses["410"] = object{"description": "Node removed"}
		}
		paths[path] = object{strings.ToLower(method): op}
	}
	if len(ops) != 0 {
		return fmt.Errorf("unregistered manual operations in operator document")
	}
	return nil
}
