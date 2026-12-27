package contract

import (
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

type predicate func(json.RawMessage) bool

// Keys and bounds follow the closed Fastify schemas. An invalid or unexpected
// field drops the entire detail; the audit event still records the outcome.
func object(fields map[string]predicate) predicate {
	return func(raw json.RawMessage) bool {
		var values map[string]json.RawMessage
		if json.Unmarshal(raw, &values) != nil || values == nil {
			return false
		}
		for key, check := range fields {
			name := strings.TrimSuffix(key, "?")
			value, ok := values[name]
			if !ok && key != name {
				continue
			}
			if !ok || !check(value) {
				return false
			}
			delete(values, name)
		}
		return len(values) == 0
	}
}
func array(maxLen int, element predicate) predicate {
	return func(raw json.RawMessage) bool {
		var values []json.RawMessage
		if json.Unmarshal(raw, &values) != nil || values == nil || len(values) > maxLen {
			return false
		}
		for _, value := range values {
			if !element(value) {
				return false
			}
		}
		return true
	}
}
func textValue(check func(string) bool) predicate {
	return func(raw json.RawMessage) bool {
		var s *string
		return json.Unmarshal(raw, &s) == nil && s != nil && check(*s)
	}
}
func textLength(maxLen int) predicate {
	return textValue(func(s string) bool { return len(utf16.Encode([]rune(s))) <= maxLen })
}
func choice(options ...string) predicate {
	return textValue(func(s string) bool { return slices.Contains(options, s) })
}
func nonnegative(raw json.RawMessage) bool {
	var n *float64
	return json.Unmarshal(raw, &n) == nil && n != nil && *n >= 0 && *n <= 9007199254740991 && math.Trunc(*n) == *n
}
func utcTimestamp(s string) bool {
	if !strings.HasSuffix(s, "Z") || strings.Contains(s, ",") {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, s)
	return err == nil
}

var bulkID = regexp.MustCompile(`(?i)^[0-9a-f-]{36}$`)

func auditDetailRules() map[string]predicate {
	isoStamp := textValue(utcTimestamp)
	loginFields := object(map[string]predicate{"twoFactor": func(v json.RawMessage) bool { return string(v) == "true" || string(v) == "false" }, "locked?": func(v json.RawMessage) bool { return string(v) == "true" }})
	cascadeFields := object(map[string]predicate{"nodes": nonnegative, "directions": nonnegative})
	policyFields := object(map[string]predicate{"nodes": nonnegative, "rules": nonnegative})
	policyRef := object(map[string]predicate{"policyId": textValue(func(s string) bool { _, r := httpjson.ParseUUID("policyId", s); return r == nil }), "policyLabel": textLength(128)})
	scopesFields := object(map[string]predicate{"scopes": array(32, textLength(64))})
	expectationVersion := textValue(func(s string) bool {
		n, err := strconv.ParseInt(s, 10, 64)
		return err == nil && n >= 0 && strconv.FormatInt(n, 10) == s
	})
	expectationVersions := object(map[string]predicate{"versionBefore": expectationVersion, "versionAfter": expectationVersion})
	return map[string]predicate{
		"auth.login":     loginFields,
		"admin.register": nil, "admin.password.change": nil, "admin.2fa.enable": nil, "admin.2fa.disable": nil,
		"apiToken.create": scopesFields, "apiToken.revoke": scopesFields,
		"apiToken.update": object(map[string]predicate{"changed": array(3, choice("name", "scopes", "operations"))}),
		"settings.update": object(map[string]predicate{"changed": array(64, textLength(64))}),
		"users.bulk":      object(map[string]predicate{"action": choice("extend", "reset-traffic", "revoke", "delete", "enable", "disable"), "requested": nonnegative, "succeeded": nonnegative, "failed": nonnegative, "expireDays?": nonnegative, "userIds": array(500, textValue(bulkID.MatchString))}),
		"user.delete":     object(map[string]predicate{"erasedAfter": isoStamp}), "user.credentials.reissue": nil,
		"node.connLog.clear":          object(map[string]predicate{"outcome": array(8, object(map[string]predicate{"source": choice("journal", "syslog"), "state": choice("cleared", "absent", "failed")}))}),
		"node.ipCheck.version":        object(map[string]predicate{"check": choice("e4.country.v1", "e4.gemini.v1", "e4.nat_ip.v1"), "mode": choice("observe"), "version": nonnegative}),
		"node.addressExpectation.set": expectationVersions, "node.addressExpectation.clear": expectationVersions,
		"node.sessions.restart": nil, "node.cert.rotate": object(map[string]predicate{"notAfter": isoStamp}),
		"cascade.create": cascadeFields, "cascade.update": cascadeFields, "cascade.delete": cascadeFields, "cascade.enable": cascadeFields, "cascade.disable": cascadeFields,
		"nodePolicy.create": policyFields, "nodePolicy.update": policyFields, "nodePolicy.delete": policyFields, "nodePolicy.attach": policyRef, "nodePolicy.detach": policyRef,
	}
}
