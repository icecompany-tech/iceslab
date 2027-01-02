package contract

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/netip"
	"strconv"
	"strings"
	"unicode"
)

// CheckInput is one CHECK-01 v1 request on stdin. Credentials remain
// references. The executor owns both the routing decision and the deadline.
type CheckInput struct {
	Schema           int            `json:"schema"`
	Check            string         `json:"check"`
	Version          int            `json:"version"`
	Mode             string         `json:"mode"`
	NodeID           string         `json:"nodeId"`
	AddressID        string         `json:"addressId"`
	SourceIP         string         `json:"sourceIp"`
	ExpectedPublicIP string         `json:"expectedPublicIp"`
	Params           jsontext.Value `json:"params"`
}

// CheckOutput is one untrusted stdout document. Evidence is opaque. Its
// contents cannot attest a path, change a version or set a validity window.
type CheckOutput struct {
	Status    string         `json:"status"`
	Value     jsontext.Value `json:"value"`
	Reason    string         `json:"reason"`
	LatencyMS int64          `json:"latencyMs"`
	Evidence  jsontext.Value `json:"evidence"`
}

// DecodeCheckInput validates the v1 envelope. Parameter schema validation
// belongs to the published check definition.
func DecodeCheckInput(raw []byte) (CheckInput, error) {
	var in CheckInput
	if !checkEnvelope(raw, &in) || in.Schema != 1 || in.Version <= 0 ||
		!checkIdentifier(in.Check) || !checkIdentifier(in.NodeID) || !checkIdentifier(in.AddressID) ||
		(in.Mode != "egress" && in.Mode != "ingress" && in.Mode != "path") || in.Params.Kind() != '{' {
		return CheckInput{}, errors.New("invalid check input")
	}
	source, e1 := netip.ParseAddr(in.SourceIP)
	expected, e2 := netip.ParseAddr(in.ExpectedPublicIP)
	if e1 != nil || e2 != nil || !source.IsGlobalUnicast() || !expected.IsGlobalUnicast() ||
		source.Zone() != "" || expected.Zone() != "" || source.Is4In6() || expected.Is4In6() || expected.IsPrivate() ||
		source.String() != in.SourceIP || expected.String() != in.ExpectedPublicIP {
		return CheckInput{}, errors.New("invalid check address")
	}
	return in, nil
}

// DecodeCheckOutput rejects extra fields (including runner-owned metadata),
// duplicate keys, multiple documents, and statuses derived by the executor.
func DecodeCheckOutput(raw []byte) (CheckOutput, error) {
	var out CheckOutput
	if !checkEnvelope(raw, &out) || out.LatencyMS < 0 || !checkEvidence(out.Evidence) ||
		(out.Status != "pass" && out.Status != "fail" && out.Status != "unknown") ||
		len(out.Reason) > 256 || strings.IndexFunc(out.Reason, unicode.IsControl) >= 0 ||
		(out.Status != "pass" && strings.TrimSpace(out.Reason) == "") ||
		(out.ValueType() == "" && !(out.Status == "unknown" && out.Value.Kind() == 'n')) {
		return CheckOutput{}, errors.New("invalid check output")
	}
	return out, nil
}

// ValueType reports one of the property types supported by schema 1. Empty
// denotes an invalid value or absence of an observation on unknown results.
func (out CheckOutput) ValueType() string {
	switch out.Value.Kind() {
	case 't', 'f':
		return "bool"
	case '0':
		// Reject a syntactically valid number that overflows a numeric filter.
		if _, err := strconv.ParseFloat(string(out.Value), 64); err != nil {
			return ""
		}
		return "number"
	case '"':
		return "string"
	case '[':
		var values []jsontext.Value
		if json.Unmarshal(out.Value, &values) != nil {
			return ""
		}
		seen := make(map[string]bool, len(values))
		for _, item := range values {
			var s string
			if item.Kind() != '"' || json.Unmarshal(item, &s) != nil || seen[s] {
				return ""
			}
			seen[s] = true
		}
		return "set"
	}
	return ""
}

// Evidence may contain service-specific objects and arrays, but never
// executor-owned fields. Inspect decoded member names at every depth, not
// string values, so a diagnostic can still describe a field by name.
func checkEvidence(raw jsontext.Value) bool {
	if raw.Kind() != '{' {
		return false
	}
	d := jsontext.NewDecoder(bytes.NewReader(raw))
	for {
		tok, err := d.ReadToken()
		if err != nil {
			return errors.Is(err, io.EOF)
		}
		if tok.Kind() != '"' {
			continue
		}
		kind, n := d.StackIndex(d.StackDepth())
		if kind != '{' || n%2 == 0 {
			continue
		}
		name := strings.Map(func(r rune) rune {
			if r == '-' || r == '_' || r == '.' || unicode.IsSpace(r) {
				return -1
			}
			return unicode.ToLower(r)
		}, tok.String())
		switch name {
		case "", "schema", "check", "version", "codeversion", "revision", "runid", "mode",
			"nodeid", "addressid", "sourceip", "expectedpublicip", "observedip", "observedpublicip",
			"point", "observationpoint", "startedat", "finishedat", "duration", "durationms",
			"expiresat", "ttl", "ttlms", "timeout", "timeoutms", "isolationok", "controlok",
			"dnsbound", "pathbound", "outcome", "valuetype", "automatic", "connectionfailureisfail":
			return false
		}
	}
}

func checkIdentifier(s string) bool {
	return len(s) > 0 && len(s) <= 128 && strings.TrimSpace(s) == s && strings.IndexFunc(s, unicode.IsControl) < 0
}

// The runner must enforce the same cap before buffering. A typed
// decode alone cannot distinguish a missing latency from a real zero.
func checkEnvelope(raw []byte, dst any) bool {
	if len(raw) > 64<<10 {
		return false
	}
	var fields map[string]jsontext.Value
	if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(raw, dst, json.RejectUnknownMembers(true)) != nil {
		return false
	}
	switch dst.(type) {
	case *CheckInput:
		if len(fields) != 9 {
			return false
		}
	case *CheckOutput:
		if len(fields) != 5 {
			return false
		}
	default:
		return false
	}
	for name, val := range fields {
		if name != "value" && val.Kind() == 'n' {
			return false
		}
	}
	return true
}
