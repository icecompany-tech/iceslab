// Package publicsub implements the external contract of the subscription routes.
package publicsub

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode"

	delivery "github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

// Query contains validated request data. Format includes a client slug override.
// An empty format leaves the choice to response rules and the Accept fallback.
type Query struct {
	Format, Bundle, Routing, Lang                    string
	Template, Node                                   *string
	Fragment                                         *bool
	TopN                                             int
	Protocols                                        []string
	Download, HTML                                   bool
	UserAgent, Accept, AcceptLanguage, HWID, Country string
}

// Error's Body is safe to send on the public route. Error() deliberately
// omits request input so it can also be used in operational logs.
type Error httpjson.Answer

func (e *Error) Error() string { return fmt.Sprintf("public subscription HTTP %d", e.Status) }

func refusal(status int, code, message string) *Error {
	return &Error{Status: status, Body: map[string]any{"error": code, "message": message}}
}

func checked(c *httpjson.Check) *Error {
	if r := c.Refusal(); r != nil {
		return (*Error)(httpjson.Refused(400, r))
	}
	return nil
}

// ValidateToken runs before the canary hook and before parsing any query field.
func ValidateToken(token string) *Error {
	var c httpjson.Check
	c.Length("token", token, 8, 128)
	return checked(&c)
}

func trimJS(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		return unicode.Is(unicode.Zs, r) || strings.ContainsRune("\t\n\v\f\r\ufeff\u2028\u2029", r)
	})
}

// quote is JSON.stringify(string), including literal U+2028 and U+2029.
func quote(s string) string {
	b, _ := httpjson.Marshal(s)
	return render.PublicJSONText(string(b))
}

func parseProtocols(raw string) ([]string, *Error) {
	known := delivery.ProtocolNames()
	asked := make(map[string]bool)
	for part := range strings.SplitSeq(raw, ",") {
		p := strings.ToLower(trimJS(part))
		if p == "" {
			continue
		}
		if !slices.Contains(known, p) {
			e := refusal(400, "SUBSCRIPTION_PROTOCOL_UNKNOWN", "unknown protocol "+quote(p)+" in ?protocols=. The panel's protocols are: "+strings.Join(known, ", "))
			e.Body["protocol"], e.Body["known"] = p, known
			return nil, e
		}
		asked[p] = true
	}
	var protocolFilter []string
	for _, p := range known {
		if asked[p] {
			protocolFilter = append(protocolFilter, p)
		}
	}
	return protocolFilter, nil
}

func parseQuery(values url.Values, client *string) (Query, *Error) {
	var q Query
	formats := delivery.FormatNames()
	if client != nil {
		const slugs = "mihomo, stash, clash, singbox, json, base64, raw"
		switch *client {
		case "base64":
			values.Set("format", "plain")
		case "mihomo", "stash", "clash", "singbox", "json", "raw":
			values.Set("format", *client)
		default:
			return q, refusal(404, "UNKNOWN_CLIENT", "unknown client "+quote(*client)+" in the path. This build answers: "+slugs)
		}
	}
	if f := values["format"]; len(f) == 1 && !slices.Contains(formats, f[0]) {
		return q, refusal(400, "UNKNOWN_FORMAT", "unknown subscription format "+quote(f[0])+". This build serves: "+strings.Join(formats, ", "))
	}
	if v := values["protocols"]; len(v) == 1 {
		protocols, err := parseProtocols(v[0])
		if err != nil {
			return q, err
		}
		q.Protocols = protocols
	}
	var c httpjson.Check
	enum := func(field string, accepted []string) string {
		v := values[field]
		if len(v) == 0 {
			return ""
		}
		if len(v) == 1 && c.Enum(field, v[0], accepted) {
			return v[0]
		}
		if len(v) > 1 {
			c.Enum(field, "", accepted)
		}
		return ""
	}
	str := func(field string, minLen, maxLen int, trim bool) *string {
		v := values[field]
		if len(v) == 0 {
			return nil
		}
		if len(v) > 1 {
			c.Issue(map[string]any{"expected": "string", "code": "invalid_type", "path": []string{field}, "message": "Invalid input: expected string, received array"})
			return nil
		}
		s := v[0]
		if trim {
			s = trimJS(s)
		}
		if !c.Length(field, s, minLen, maxLen) {
			return nil
		}
		return &s
	}
	q.Format = enum("format", formats)
	q.Bundle = enum("bundle", []string{"selector", "url-test", "flat", "balancer"})
	if top := values["topN"]; len(top) > 0 {
		minN, maxN := 1.0, 32.0
		n, ok := c.Number("topN", strings.Join(top, ","), httpjson.NumberRules{Int: true, Min: &minN, Max: &maxN})
		if ok {
			q.TopN = int(n)
		}
	}
	q.Routing = enum("routing", []string{"proxy-all", "ru-split", "cn-split"})
	q.Template = str("template", 1, 64, true)
	if f := enum("fragment", []string{"0", "1"}); f != "" {
		q.Fragment = new(f == "1")
	}
	q.Node = str("node", 1, 64, false)
	q.Lang = enum("lang", []string{"ru", "en"})
	q.Download = enum("dl", []string{"0", "1"}) == "1"
	str("protocols", 0, 256, false)
	return q, checked(&c)
}
