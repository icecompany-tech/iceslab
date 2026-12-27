package ipchecks

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxScriptInput  = 64 << 10
	maxScriptOutput = 16 << 10
)

// ScriptInput exposes only the v1 fields. The trusted executor keeps the
// route, observer, timing, policy and run identity outside the script.
func ScriptInput(d VersionedDefinition) ([]byte, error) {
	if err := d.Validate(); err != nil {
		return nil, err
	}
	params := make(map[string]any, len(d.Params))
	for _, p := range d.Params {
		switch p.Kind {
		case ParameterString:
			params[p.Name] = p.String
		case ParameterBool:
			params[p.Name] = p.Bool
		case ParameterNumber:
			params[p.Name] = p.Number
		case ParameterSet:
			params[p.Name] = p.Set
		default:
			return nil, ErrInvalidDefinition
		}
	}
	b, err := json.Marshal(map[string]any{
		"schema": d.Schema, "check": d.Check, "version": d.Version, "mode": d.Mode,
		"nodeId": d.NodeID, "addressId": d.AddressID, "sourceIp": d.SourceIP,
		"expectedPublicIp": d.ExpectedPublicIP, "params": params,
	})
	if err != nil || len(b) >= maxScriptInput {
		return nil, ErrInvalidDefinition
	}
	return append(b, '\n'), nil
}

// ScriptExecution is assigned by the runner, never decoded from stdout.
// The runner enforces the deadline independently and closes the output pipe.
type ScriptExecution struct {
	RunID                 string
	StartedAt, FinishedAt time.Time
	TimedOut, Failed      bool
}

// ReadScriptResult consumes one bounded v1 object. No raw diagnostics or
// arbitrary evidence fields are persisted. Assess must separately validate
// trusted observer and control evidence before the result is usable.
func ReadScriptResult(d VersionedDefinition, kind ParameterKind, run ScriptExecution, out io.Reader) ScriptResult {
	r := ScriptResult{RunID: run.RunID, Ref: d.Ref(), StartedAt: run.StartedAt, FinishedAt: run.FinishedAt, Status: StatusUnknown, Reason: ReasonInvalidResponse}
	if d.Validate() != nil || !validToken(run.RunID) || run.StartedAt.IsZero() || run.FinishedAt.Before(run.StartedAt) {
		return r
	}
	if run.TimedOut || run.FinishedAt.Sub(run.StartedAt) > d.Timeout {
		r.Reason = ReasonTimeout
		return r
	}
	if run.Failed || out == nil {
		return r
	}
	b, err := io.ReadAll(io.LimitReader(out, maxScriptOutput+1))
	if err != nil || len(b) > maxScriptOutput || !utf8.Valid(b) {
		return r
	}
	fields, ok := scriptObject(b, "status", "value", "reason", "latencyMs", "evidence")
	if !ok || !validScriptMetadata(fields, d.Timeout) {
		return r
	}
	var status Status
	var reason string
	if json.Unmarshal(fields["status"], &status) != nil || (status != StatusPass && status != StatusFail && status != StatusUnknown) {
		return r
	}
	if raw, exists := fields["reason"]; exists && (json.Unmarshal(raw, &reason) != nil || len(reason) > 80 || !validToken(reason)) {
		return r
	}
	code := ReasonCode(strings.ToLower(reason))
	if terminalUnknownReason(code) != "" {
		r.Reason = code
		return r
	}
	if code == ReasonExpired || (status == StatusPass && code == ReasonFailed) || (status == StatusFail && code == ReasonPass) {
		return r
	}
	if status == StatusUnknown {
		return r
	}
	value, ok := scriptValue(kind, fields["value"])
	if !ok {
		return r
	}
	r.Status, r.Value = status, value
	if status == StatusPass {
		r.Reason = ReasonPass
	} else {
		r.Reason = ReasonFailed
	}
	return r
}

func scriptObject(b []byte, allowed ...string) (map[string]json.RawMessage, bool) {
	dec := json.NewDecoder(bytes.NewReader(b))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		tok, err := dec.Token()
		k, ok := tok.(string)
		var raw json.RawMessage
		if err != nil || !ok || !slices.Contains(allowed, k) || fields[k] != nil || dec.Decode(&raw) != nil || string(raw) == "null" {
			return nil, false
		}
		fields[k] = raw
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return nil, false
	}
	_, err := dec.Token()
	return fields, err == io.EOF
}

func validScriptMetadata(fields map[string]json.RawMessage, timeout time.Duration) bool {
	var latency int64
	if b, ok := fields["latencyMs"]; ok && (json.Unmarshal(b, &latency) != nil || latency < 0 || latency > timeout.Milliseconds()) {
		return false
	}
	if b, ok := fields["evidence"]; ok {
		e, valid := scriptObject(b, "httpStatus")
		if !valid {
			return false
		}
		var code int
		if raw, ok := e["httpStatus"]; ok && (json.Unmarshal(raw, &code) != nil || code < 100 || code > 599) {
			return false
		}
	}
	return true
}

func scriptValue(kind ParameterKind, b json.RawMessage) (string, bool) {
	if len(b) == 0 || len(b) > 4096 || string(b) == "null" {
		return "", false
	}
	switch kind {
	case ParameterString:
		var s string
		if json.Unmarshal(b, &s) != nil || !scriptText(s) {
			return "", false
		}
		return s, true
	case ParameterBool:
		return string(b), string(b) == "true" || string(b) == "false"
	case ParameterNumber:
		var n float64
		if json.Unmarshal(b, &n) != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			return "", false
		}
		canonical, err := json.Marshal(n)
		return string(canonical), err == nil
	case ParameterSet:
		var values []string
		if json.Unmarshal(b, &values) != nil || len(values) > 64 {
			return "", false
		}
		slices.Sort(values)
		for i, v := range values {
			if !scriptText(v) || (i > 0 && v == values[i-1]) {
				return "", false
			}
		}
		canonical, err := json.Marshal(values)
		return string(canonical), err == nil
	}
	return "", false
}

func scriptText(s string) bool {
	return len(s) > 0 && len(s) <= 256 && !strings.ContainsRune(s, utf8.RuneError) && strings.IndexFunc(s, unicode.IsControl) < 0
}
