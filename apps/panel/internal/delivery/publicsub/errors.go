package publicsub

import (
	"fmt"
	"slices"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

func NotFound() *Error { return refusal(404, "NOT_FOUND", "Subscription not found") }

func Forbidden(reason string) *Error {
	e := refusal(403, "FORBIDDEN", "Subscription is "+strings.ToLower(reason))
	e.Body["reason"] = reason
	return e
}

func HWIDDenied(active, limit int) *Error {
	e := refusal(403, "HWID_LIMIT", fmt.Sprintf("Device limit reached (%d/%d)", active, limit))
	e.Body["active"], e.Body["limit"] = active, limit
	return e
}

// FormatRefusal maps the public rendering and lookup errors. Other failures
// go back to the caller, which distinguishes an unavailable mirror from 500.
func FormatRefusal(r *kernel.Refusal, format string, template *string) *Error {
	if r == nil {
		return nil
	}
	switch r.Code {
	case "NOT_FOUND":
		return NotFound()
	case "FORBIDDEN":
		return (*Error)(httpjson.Refused(403, r))
	case "DEVICE_RULE_LIST_UNAVAILABLE":
		return (*Error)(httpjson.Refused(422, r))
	case "SUBSCRIPTION_NODE_UNKNOWN", "SUBSCRIPTION_PROTOCOL_EMPTY":
		return (*Error)(httpjson.Refused(404, r))
	case "TEMPLATE_NOT_FOR_FORMAT":
		return refusal(400, r.Code, "the "+format+" format takes no template; templates frame mihomo, clash, stash, clash-legacy, singbox, xrayjson and xrayjson-array")
	case "TEMPLATE_NOT_FOUND":
		typ := format
		switch format {
		case "clash":
			typ = "mihomo"
		case "clash-legacy":
			typ = "clash"
		case "xrayjson":
			typ = "xray-json"
		case "xrayjson-array":
			typ = "xray-json-array"
		}
		name := "undefined"
		if template != nil {
			name = quote(*template)
		}
		return refusal(404, r.Code, "no "+typ+" template named "+name)
	}
	return nil
}

// EmptyNarrowing is used only when an explicit protocol filter left no
// encodable endpoints. Comment-capable files carry the explanation as text.
func EmptyNarrowing(format string, asked, available []string) (string, *Error) {
	var missing, notCarried, parts []string
	for _, p := range asked {
		if slices.Contains(available, p) {
			notCarried = append(notCarried, p)
		} else {
			missing = append(missing, p)
		}
	}
	if len(missing) > 0 {
		message := "this subscription has no hosts of " + strings.Join(missing, ", ")
		if len(available) > 0 {
			message += " (it has " + strings.Join(available, ", ") + ")"
		}
		parts = append(parts, message)
	}
	if len(notCarried) > 0 {
		word := "link"
		if len(notCarried) == 1 && notCarried[0] == "amneziawg" {
			word = "key"
		}
		whose := "its"
		if len(notCarried) > 1 {
			whose = "their"
		}
		parts = append(parts, "the "+format+" format does not carry "+strings.Join(notCarried, ", ")+"; "+whose+" "+word+" is on the subscription page")
	}
	message := strings.Join(parts, "; ")
	switch format {
	case "clash", "mihomo", "stash", "clash-legacy", "wgconf", "surge", "quantumultx", "loon":
		return "# " + message + "\n", nil
	}
	e := refusal(404, "SUBSCRIPTION_PROTOCOL_EMPTY", message)
	e.Body["protocols"] = append([]string{}, asked...)
	e.Body["available"] = append([]string{}, available...)
	return "", e
}
