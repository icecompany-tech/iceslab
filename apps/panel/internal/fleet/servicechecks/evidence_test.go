package servicechecks_test

import (
	"bytes"
	"testing"
	"time"

	checks "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/servicechecks"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

const ok = `{"status":"pass","value":"CH","reason":"region_match","latencyMs":340,"evidence":{"httpStatus":200}}`
const negative = `{"status":"fail","value":"DE","reason":"region_mismatch","latencyMs":340,"evidence":{"httpStatus":200}}`

func fixture() (checks.Plan, checks.Observation, checks.Completion) {
	start := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	plan := checks.Plan{
		Input: wire.CheckInput{Schema: 1, Check: "catalog.region", Version: 3, Mode: "egress", NodeID: "exit-a", AddressID: "source-1", SourceIP: "10.0.0.3", ExpectedPublicIP: "203.0.113.8", Params: []byte(`{"region":"CH"}`)},
		Point: "pilot", Revision: "pub-v3", RunID: "first", ValueType: "string", Timeout: time.Second, TTL: 6 * time.Hour, Automatic: true,
	}
	o := checks.Observation{RunID: "first", Point: "pilot", NodeID: "exit-a", AddressID: "source-1", ObservedIP: "203.0.113.8", SourceIP: "10.0.0.3", Mode: "egress", StartedAt: start, ControlOK: true, IsolationOK: true, DNSBound: true, PathBound: true}
	c := checks.Completion{RunID: "first", ObservedIP: "203.0.113.8", FinishedAt: start.Add(400 * time.Millisecond), Outcome: "completed", ControlOK: true, DNSBound: true, PathBound: true}
	return plan, o, c
}

func prepare(t *testing.T, p checks.Plan, o checks.Observation) checks.Run {
	t.Helper()
	r, err := checks.Prepare(p, o)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestCheckPilotPoolSelectsOneAddressOnSameNode(t *testing.T) {
	var pool []string
	for _, id := range []string{"source-1", "source-2"} {
		p, o, c := fixture()
		stdout := negative
		if id == "source-2" {
			p.Input.SourceIP, o.SourceIP = "10.0.0.4", "10.0.0.4"
			p.Input.ExpectedPublicIP, o.ObservedIP, c.ObservedIP = "203.0.113.9", "203.0.113.9", "203.0.113.9"
			p.Input.AddressID, o.AddressID = id, id
			p.RunID, o.RunID, c.RunID = "second", "second", "second"
			stdout = ok
		}
		run := prepare(t, p, o)
		in, err := wire.DecodeCheckInput(run.Stdin())
		if err != nil || in.AddressID != id || in.SourceIP != o.SourceIP || in.ExpectedPublicIP != c.ObservedIP {
			t.Fatal("runner lost address binding")
		}
		result := run.Record(c, []byte(stdout))
		if id == "source-1" && result.StatusAt(p, c.FinishedAt) != "fail" {
			t.Fatal("lost genuine negative measurement")
		}
		if result.Eligible(p, c.FinishedAt) {
			pool = append(pool, id)
		}
		s := result.Summary()
		if s.Check != p.Input.Check || s.Version != 3 || s.ObservedIP != o.ObservedIP || s.RunID != p.RunID || s.Point != p.Point || s.FinishedAt.Sub(s.StartedAt) != 400*time.Millisecond || !s.ExpiresAt.Equal(o.StartedAt.Add(p.TTL)) {
			t.Fatal("missing trusted evidence")
		}
	}
	if len(pool) != 1 || pool[0] != "source-2" {
		t.Fatalf("wrong pool: %v", pool)
	}
}

func TestCheckPreflightRefusesUnverifiedRoutes(t *testing.T) {
	p, o, _ := fixture()
	for name, change := range map[string]func(*checks.Observation){
		"changed NAT":         func(o *checks.Observation) { o.ObservedIP = "203.0.113.9" },
		"missing isolation":   func(o *checks.Observation) { o.IsolationOK = false },
		"unavailable control": func(o *checks.Observation) { o.ControlOK = false },
		"foreign point":       func(o *checks.Observation) { o.Point = "other" },
		"foreign run":         func(o *checks.Observation) { o.RunID = "other" },
		"DNS fallback":        func(o *checks.Observation) { o.DNSBound = false },
		"path fallback":       func(o *checks.Observation) { o.PathBound = false },
		"foreign source":      func(o *checks.Observation) { o.SourceIP = "10.0.0.4" },
		"wrong mode":          func(o *checks.Observation) { o.Mode = "ingress" },
		"foreign node":        func(o *checks.Observation) { o.NodeID = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			alt := o
			change(&alt)
			if run, err := checks.Prepare(p, alt); err == nil || len(run.Stdin()) > 0 {
				t.Fatal("released stdin without verification")
			}
		})
	}
}

func TestCheckCannotOverrideRunnerEvidence(t *testing.T) {
	p, o, c := fixture()
	run := prepare(t, p, o)
	for name, change := range map[string]func(*checks.Completion){
		"CAPTCHA":          func(c *checks.Completion) { c.Outcome = "captcha" },
		"unknown runner":   func(c *checks.Completion) { c.Outcome = "" },
		"control":          func(c *checks.Completion) { c.ControlOK = false },
		"target changed":   func(c *checks.Completion) { c.ObservedIP = "203.0.113.9" },
		"redirect":         func(c *checks.Completion) { c.PathBound = false },
		"resolver":         func(c *checks.Completion) { c.DNSBound = false },
		"timeout":          func(c *checks.Completion) { c.FinishedAt = o.StartedAt.Add(p.Timeout) },
		"interpreter":      func(c *checks.Completion) { c.Outcome = "error" },
		"connection error": func(c *checks.Completion) { c.Outcome = "connection_error" },
		"foreign run":      func(c *checks.Completion) { c.RunID = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			alt := c
			change(&alt)
			r := run.Record(alt, []byte(ok))
			if r.StatusAt(p, alt.FinishedAt) != "unknown" || r.Eligible(p, alt.FinishedAt) || r.Summary().Reason == "" {
				t.Fatal("untrusted pass accepted")
			}
		})
	}
	for _, raw := range []string{"", ok + ok, `{"status":"pass"}`, `{"timeout":400,` + ok[1:], `{"observedIp":"203.0.113.8",` + ok[1:]} {
		r := run.Record(c, []byte(raw))
		if r.Summary().Reason != "invalid_output" || r.Eligible(p, c.FinishedAt) {
			t.Fatal("invalid script output accepted")
		}
	}
	p.ConnectionFailureIsFail = true
	c.Outcome = "connection_error"
	run = prepare(t, p, o)
	if r := run.Record(c, nil); r.StatusAt(p, c.FinishedAt) != "fail" {
		t.Fatal("explicit policy ignored")
	}
	c.ControlOK = false
	if r := run.Record(c, nil); r.StatusAt(p, c.FinishedAt) != "unknown" {
		t.Fatal("failed control gave negative verdict")
	}
}

func TestCheckFreshnessAndIndependentProperties(t *testing.T) {
	p, o, c := fixture()
	r := prepare(t, p, o).Record(c, []byte(ok))
	expiry := o.StartedAt.Add(p.TTL)
	if !r.Eligible(p, expiry.Add(-time.Nanosecond)) || r.StatusAt(p, expiry) != "stale" || r.Eligible(p, o.StartedAt) {
		t.Fatal("invalid freshness window")
	}
	for name, change := range map[string]func(*checks.Plan){
		"same IP new parameters": func(p *checks.Plan) { p.Input.Params = []byte(`{"region":"DE"}`) },
		"new code":               func(p *checks.Plan) { p.Input.Version++ },
		"rollback":               func(p *checks.Plan) { p.Revision = "new-publication" },
		"new address":            func(p *checks.Plan) { p.Input.AddressID = "source-2" },
		"changed NAT":            func(p *checks.Plan) { p.Input.ExpectedPublicIP = "203.0.113.9" },
		"new observation point":  func(p *checks.Plan) { p.Point = "new-point" },
		"another service":        func(p *checks.Plan) { p.Input.Check = "youtube.playback" },
		"another attempt":        func(p *checks.Plan) { p.RunID = "retry" },
		"extended TTL":           func(p *checks.Plan) { p.TTL *= 2 },
	} {
		t.Run(name, func(t *testing.T) {
			alt := p
			change(&alt)
			if r.StatusAt(alt, c.FinishedAt) != "stale" || r.Eligible(alt, c.FinishedAt) {
				t.Fatal("reused evidence for another plan")
			}
		})
	}
	p.Automatic = false
	r = prepare(t, p, o).Record(c, []byte(ok))
	if r.StatusAt(p, c.FinishedAt) != "pass" || r.Eligible(p, c.FinishedAt) {
		t.Fatal("observation changed routing eligibility")
	}
}

func TestCheckPropertyTypes(t *testing.T) {
	for _, tc := range []struct {
		kind, raw string
		pass      bool
	}{
		{"bool", "true", true}, {"bool", "false", true}, {"bool", "0", false}, {"string", `"CH"`, true},
		{"number", "3.5", true}, {"set", `["a","b"]`, true}, {"set", `["a","a"]`, false}, {"set", `[null]`, false},
	} {
		p, o, c := fixture()
		p.ValueType = tc.kind
		r := prepare(t, p, o).Record(c, bytes.Replace([]byte(ok), []byte(`"CH"`), []byte(tc.raw), 1))
		if r.Eligible(p, c.FinishedAt) != tc.pass {
			t.Errorf("incorrect verdict for %s %s", tc.kind, tc.raw)
		}
	}
}

func TestCheckPolicyBeforeLaunch(t *testing.T) {
	p, o, _ := fixture()
	for name, change := range map[string]func(*checks.Plan){
		"missing TTL":          func(p *checks.Plan) { p.TTL = 0 },
		"missing timeout":      func(p *checks.Plan) { p.Timeout = 0 },
		"missing code version": func(p *checks.Plan) { p.Input.Version = 0 },
		"missing publication":  func(p *checks.Plan) { p.Revision = "" },
		"bad params":           func(p *checks.Plan) { p.Input.Params = []byte("{") },
		"untyped":              func(p *checks.Plan) { p.ValueType = "" },
	} {
		t.Run(name, func(t *testing.T) {
			alt := p
			change(&alt)
			if run, err := checks.Prepare(alt, o); err == nil || len(run.Stdin()) != 0 {
				t.Fatal("released invalid plan")
			}
		})
	}
}

func TestCheckResultIsolation(t *testing.T) {
	p, o, c := fixture()
	run := prepare(t, p, o)
	changed := run.Stdin()
	changed[0] = '!'
	if _, err := wire.DecodeCheckInput(run.Stdin()); err != nil {
		t.Fatal("stdin escaped by reference")
	}
	raw := []byte(`{"status":"pass","value":"CH","reason":"ok","latencyMs":900,"evidence":{"httpStatus":200}}`)
	r := run.Record(c, raw)
	s := r.Summary()
	if r.StatusAt(p, c.FinishedAt) != "pass" || s.Version != 3 || s.ObservedIP != o.ObservedIP || s.ExpiresAt.Sub(o.StartedAt) != p.TTL || s.FinishedAt.Sub(s.StartedAt) != 400*time.Millisecond {
		t.Fatal("evidence changed trusted fields")
	}
	r.Output().Value[1] = '!'
	if string(r.Output().Value) != `"CH"` {
		t.Fatal("caller changed evidence in place")
	}
	p.Input.Params[2] = 'x'
	if r.Eligible(p, c.FinishedAt) {
		t.Fatal("parameter change reused positive")
	}
	if (checks.Result{}).Eligible(p, c.FinishedAt) {
		t.Fatal("zero result eligible")
	}
}

func TestCheckInvalidReportsAreUnknown(t *testing.T) {
	p, o, c := fixture()
	r := prepare(t, p, o)
	for name, raw := range map[string][]byte{
		"metadata in nested array": []byte(`{"status":"pass","value":"CH","reason":"ok","latencyMs":1,"evidence":{"steps":[{"observedIp":"203.0.113.9","version":1,"ttl":0}]}}`),
		"unknown wrong type":       []byte(`{"status":"unknown","value":true,"reason":"unknown","latencyMs":1,"evidence":{}}`),
		"unknown extra field":      []byte(`{"extra":"x",` + ok[1:]),
		"duplicate field":          []byte(`{"status":"pass",` + ok[1:]),
		"multiple documents":       []byte(ok + "\n" + ok),
		"truncated":                []byte(ok[:len(ok)-1]),
		"overflow":                 append([]byte(ok), bytes.Repeat([]byte(" "), 64<<10)...),
	} {
		t.Run(name, func(t *testing.T) {
			result := r.Record(c, raw)
			s := result.Summary()
			if result.StatusAt(p, c.FinishedAt) != "unknown" || result.Eligible(p, c.FinishedAt) || s.Reason != "invalid_output" ||
				result.Output().Status != "" || s.ObservedIP != o.ObservedIP || s.Version != p.Input.Version || !s.ExpiresAt.Equal(o.StartedAt.Add(p.TTL)) {
				t.Fatal("invalid output accepted or changed trusted summary")
			}
		})
	}
	unknown := r.Record(c, []byte(`{"status":"unknown","value":null,"reason":"captcha","latencyMs":0,"evidence":{}}`))
	if unknown.Summary().Reason != "script_unknown" || unknown.Eligible(p, c.FinishedAt) {
		t.Fatal("unknown without an observation was misclassified")
	}
}

func TestCheckDeadlineAndContext(t *testing.T) {
	p, o, c := fixture()
	p.TTL = c.FinishedAt.Sub(o.StartedAt)
	r := prepare(t, p, o).Record(c, []byte(ok))
	if r.StatusAt(p, c.FinishedAt) != "stale" || r.Eligible(p, c.FinishedAt) {
		t.Fatal("late success received a new TTL at completion")
	}
	p.TTL += time.Nanosecond
	r = prepare(t, p, o).Record(c, []byte(ok))
	if !r.Eligible(p, c.FinishedAt) || r.Eligible(p, c.FinishedAt.Add(time.Nanosecond)) {
		t.Fatal("incorrect expiry boundary")
	}
	for name, mutate := range map[string]func(*checks.Plan){
		"node":               func(p *checks.Plan) { p.Input.NodeID = "other" },
		"source":             func(p *checks.Plan) { p.Input.SourceIP = "10.0.0.99" },
		"mode":               func(p *checks.Plan) { p.Input.Mode = "ingress" },
		"type":               func(p *checks.Plan) { p.ValueType = "bool" },
		"method":             func(p *checks.Plan) { p.ConnectionFailureIsFail = true },
		"timeout":            func(p *checks.Plan) { p.Timeout += time.Second },
		"invalid TTL":        func(p *checks.Plan) { p.TTL = -time.Second },
		"automatic disabled": func(p *checks.Plan) { p.Automatic = false },
	} {
		t.Run(name, func(t *testing.T) {
			changed := p
			mutate(&changed)
			if r.StatusAt(changed, c.FinishedAt) != "stale" || r.Eligible(changed, c.FinishedAt) {
				t.Fatal("accepted a previous context")
			}
		})
	}
}

func TestCheckConnectionFailureNeedsTrustedControl(t *testing.T) {
	p, o, c := fixture()
	c.Outcome = "connection_error"
	if prepare(t, p, o).Record(c, nil).StatusAt(p, c.FinishedAt) != "unknown" {
		t.Fatal("connection error counted as negative by default")
	}
	p.ConnectionFailureIsFail = true
	r := prepare(t, p, o)
	for _, raw := range [][]byte{[]byte(ok), []byte("{"), bytes.Repeat([]byte(" "), 65537)} {
		if r.Record(c, raw).StatusAt(p, c.FinishedAt) != "unknown" {
			t.Fatal("contradictory or invalid output counted as reliable negative")
		}
	}
}
