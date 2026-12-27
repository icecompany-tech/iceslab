// Package servicechecks binds untrusted CHECK-01 output to evidence supplied
// independently by a trusted runner. It never evaluates code or changes routes.
package servicechecks

import (
	"bytes"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"strings"
	"time"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// Plan is the trusted configuration for one check and address. Publish a new
// Revision even on rollback. Select a new RunID before each attempt so that
// a late reply cannot resurrect a previous pass after a failed probe.
type Plan struct {
	Input                   wire.CheckInput
	Revision, RunID, Point  string
	ValueType               string // bool, string, number or set of strings
	Timeout, TTL            time.Duration
	Automatic               bool // false until explicitly enabled by the operator
	ConnectionFailureIsFail bool
}

// Observation is supplied by the executor before starting a script. ObservedIP
// is the actual origin, never the ingress destination or a script assertion.
type Observation struct {
	RunID, Point, Mode, NodeID, AddressID, SourceIP, ObservedIP string
	StartedAt                                                   time.Time
	IsolationOK, ControlOK, DNSBound, PathBound                 bool
}

// Completion describes what the runner actually observed at completion.
// A failing interpreter, CAPTCHA or missing confirmation cannot record pass.
type Completion struct {
	RunID, ObservedIP              string
	FinishedAt                     time.Time
	ControlOK, PathBound, DNSBound bool
	Outcome                        string // completed, connection_error, captcha, timeout or error
}

// key binds a result to the exact script input and policy. Preserve the input
// as a digest rather than a printable copy of the script parameters.
type key struct {
	input                              [32]byte
	revision, runID, point, valueType  string
	timeout, ttl                       time.Duration
	automatic, connectionFailureIsFail bool
}

// Run holds the verified input and immutable decision parameters.
type Run struct {
	input       []byte
	identity    key
	observation Observation
	name        string
	version     int
}

// Prepare validates all runner prerequisites before releasing stdin. A failed
// attempt leaves the new RunID without positive evidence.
func Prepare(p Plan, o Observation) (Run, error) {
	if !o.IsolationOK || !o.ControlOK || !o.DNSBound || !o.PathBound || o.StartedAt.IsZero() {
		return Run{}, errors.New("check isolation or control unavailable")
	}
	if o.RunID != p.RunID || o.Point != p.Point || o.Mode != p.Input.Mode ||
		o.NodeID != p.Input.NodeID || o.AddressID != p.Input.AddressID ||
		o.SourceIP != p.Input.SourceIP || o.ObservedIP != p.Input.ExpectedPublicIP {
		return Run{}, errors.New("check observation mismatch")
	}
	input, identity, err := p.bind()
	if err != nil {
		return Run{}, err
	}
	return Run{
		input: input, identity: identity, observation: o,
		name: p.Input.Check, version: p.Input.Version,
	}, nil
}

func (p Plan) bind() ([]byte, key, error) {
	var zero key
	if strings.TrimSpace(p.RunID) == "" || strings.TrimSpace(p.Point) == "" || strings.TrimSpace(p.Revision) == "" ||
		p.Timeout <= 0 || p.TTL <= 0 {
		return nil, zero, errors.New("invalid check plan")
	}
	switch p.ValueType {
	case "bool", "string", "number", "set":
	default:
		return nil, zero, errors.New("invalid check value type")
	}
	input, err := json.Marshal(p.Input)
	if err != nil {
		return nil, zero, errors.New("invalid check parameters")
	}
	if _, err = wire.DecodeCheckInput(input); err != nil {
		return nil, zero, errors.New("invalid check input")
	}
	return input, key{
		input: sha256.Sum256(input), revision: p.Revision, runID: p.RunID, point: p.Point, valueType: p.ValueType,
		timeout: p.Timeout, ttl: p.TTL, automatic: p.Automatic, connectionFailureIsFail: p.ConnectionFailureIsFail,
	}, nil
}

// Stdin returns one v1 document without the publication policy or observation.
func (r Run) Stdin() []byte { return bytes.Clone(r.input) }

// Summary is safe for decision history. Raw stdout and diagnostic evidence can
// contain secrets and must not be copied into logs or the operator response.
type Summary struct {
	RunID, Check, Revision, Point, NodeID, AddressID, ObservedIP string
	Version                                                      int
	StartedAt, FinishedAt, ExpiresAt                             time.Time
	Reason                                                       string
}

// Result keeps the authoritative verdict private. Its zero value is unknown.
type Result struct {
	summary  Summary
	identity key
	status   string
	output   wire.CheckOutput
}

// Summary returns executor-owned timestamps and a bounded reason code.
func (r Result) Summary() Summary { return r.summary }

// Output returns the untrusted typed payload for a validated report.
func (r Result) Output() wire.CheckOutput {
	out := r.output
	out.Value = out.Value.Clone()
	out.Evidence = out.Evidence.Clone()
	return out
}

// Record classifies one completion. A script cannot set the time of the
// observation, its duration, or the deadline for using its result.
func (r Run) Record(c Completion, stdout []byte) Result {
	o := r.observation
	result := Result{identity: r.identity, status: "unknown", summary: Summary{
		RunID: o.RunID, Check: r.name, Revision: r.identity.revision, Version: r.version,
		Point: o.Point, NodeID: o.NodeID, AddressID: o.AddressID, ObservedIP: o.ObservedIP,
		StartedAt: o.StartedAt, FinishedAt: c.FinishedAt, ExpiresAt: o.StartedAt.Add(r.identity.ttl),
	}}
	switch {
	case len(r.input) == 0 || c.RunID != o.RunID || c.FinishedAt.Before(o.StartedAt):
		result.summary.Reason = "invalid_completion"
	case !c.FinishedAt.Before(o.StartedAt.Add(r.identity.timeout)) || c.Outcome == "timeout":
		result.summary.Reason = "timeout"
	case c.ObservedIP != o.ObservedIP || !c.PathBound || !c.DNSBound:
		result.summary.Reason = "path_changed"
	case !c.ControlOK:
		result.summary.Reason = "control_unavailable"
	case c.Outcome == "captcha":
		result.summary.Reason = "captcha"
	case c.Outcome == "connection_error":
		// Only the runner can attest a refused connection. Never turn
		// malformed or contradictory script output into a reliable failure.
		result.summary.Reason = "connection_error"
		if len(stdout) != 0 {
			out, err := wire.DecodeCheckOutput(stdout)
			if err != nil || out.Status != "fail" || out.ValueType() != r.identity.valueType {
				result.summary.Reason = "invalid_output"
				break
			}
		}
		if r.identity.connectionFailureIsFail {
			result.status = "fail"
		}
	case c.Outcome != "completed":
		result.summary.Reason = "runner_error"
	default:
		out, err := wire.DecodeCheckOutput(stdout)
		missing := out.Status == "unknown" && out.Value.Kind() == 'n'
		if err != nil || (!missing && out.ValueType() != r.identity.valueType) {
			result.summary.Reason = "invalid_output"
		} else {
			result.output = out
			result.status = out.Status
			result.summary.Reason = "script_" + out.Status
		}
	}
	return result
}

// StatusAt invalidates old observations at the TTL boundary or when an
// address, parameter, run, code version or policy changes.
func (r Result) StatusAt(p Plan, now time.Time) string {
	if r.status == "" || now.Before(r.summary.FinishedAt) {
		return "unknown"
	}
	_, identity, err := p.bind()
	if err != nil || identity != r.identity || !now.Before(r.summary.ExpiresAt) {
		return "stale"
	}
	return r.status
}

// Eligible tests a mandatory positive property for new pool assignments only.
// Rights, capacity, and confirmation of the current inventory are separate.
func (r Result) Eligible(p Plan, now time.Time) bool {
	return p.Automatic && r.StatusAt(p, now) == "pass"
}
