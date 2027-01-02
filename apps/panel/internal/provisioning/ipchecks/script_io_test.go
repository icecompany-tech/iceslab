package ipchecks

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestScriptIOV1(t *testing.T) {
	d := mustVersionedDefinition(t)
	run := validRun(t, d)
	x := ScriptExecution{RunID: run.Result.RunID, StartedAt: run.Result.StartedAt, FinishedAt: run.Result.FinishedAt}
	b, err := ScriptInput(d)
	var input map[string]any
	if err != nil || json.Unmarshal(b, &input) != nil || len(input) != 9 || input["sourceIp"] != d.SourceIP || input["routeId"] != nil {
		t.Fatal("unexpected v1 stdin")
	}
	params, ok := input["params"].(map[string]any)
	if !ok || params["region"] != "CH" {
		t.Fatal("params must be an object")
	}
	for _, tc := range []struct {
		kind   ParameterKind
		raw    string
		status Status
		value  string
	}{
		{ParameterString, `{"status":"fail","value":"DE","reason":"region_mismatch","latencyMs":340,"evidence":{"httpStatus":200}}`, StatusFail, "DE"},
		{ParameterBool, `{"status":"pass","value":false}`, StatusPass, "false"},
		{ParameterNumber, `{"status":"pass","value":1.25}`, StatusPass, "1.25"},
		{ParameterSet, `{"status":"pass","value":["b","a"]}`, StatusPass, `["a","b"]`},
	} {
		run.Result = ReadScriptResult(d, tc.kind, x, strings.NewReader(tc.raw))
		a, err := Assess(run)
		if err != nil || a.Status != tc.status || a.Value != tc.value || a.Ref != d.Ref() {
			t.Fatalf("bad v1 %s assessment: %v %v", tc.kind, a.Status, err)
		}
	}
}

func TestScriptIOBadStatusBeforeReason(t *testing.T) {
	d := mustVersionedDefinition(t)
	x := ScriptExecution{RunID: "bad-status", StartedAt: time.Now()}
	x.FinishedAt = x.StartedAt
	for _, raw := range []string{`{"status":"invalid","reason":"captcha"}`, `{"status":null,"reason":"timeout"}`} {
		got := ReadScriptResult(d, ParameterString, x, strings.NewReader(raw))
		if got.Status != StatusUnknown || got.Reason != ReasonInvalidResponse || got.Value != "" {
			t.Fatal("malformed status masked by reason")
		}
	}
}

func TestScriptIOUntrustedOutput(t *testing.T) {
	d := mustVersionedDefinition(t)
	run := validRun(t, d)
	x := ScriptExecution{RunID: run.Result.RunID, StartedAt: run.Result.StartedAt, FinishedAt: run.Result.FinishedAt}
	for i, b := range []string{
		`{"status":"pass","value":"CH","observerId":"fake"}`,
		`{"status":"pass","value":"CH","evidence":{"observedPublicIp":"1.1.1.1"}}`,
		`{"status":"pass","value":"CH","evidence":{"httpStatus":500,"httpStatus":200}}`,
		`{"status":"pass","value":"CH","reason":"CAPTCHA"}`,
		`{"status":"pass","value":"CH","latencyMs":-1}`,
		`{"status":"pass","value":"CH","status":"pass"}`,
		`{"status":"pass","value":"CH","Status":"fail"}`,
		`{"status":"pass","value":"CH"}{}`,
		`{"status":"pass","value":null}`,
		`{"status":"pass","value":1}`,
		`{"status":"pass","value":"CH"}` + strings.Repeat(" ", maxScriptOutput),
		"not JSON",
	} {
		r := ReadScriptResult(d, ParameterString, x, strings.NewReader(b))
		if r.Status != StatusUnknown || r.Value != "" {
			t.Fatalf("trusted invalid script output %d", i)
		}
	}
	late := x
	late.FinishedAt = late.StartedAt.Add(d.Timeout + time.Millisecond)
	if r := ReadScriptResult(d, ParameterString, late, nil); r.Reason != ReasonTimeout {
		t.Fatal("late stdout accepted")
	}
	x.TimedOut = true
	if r := ReadScriptResult(d, ParameterString, x, strings.NewReader(`{"status":"pass","value":"CH"}`)); r.Status != StatusUnknown || r.Reason != ReasonTimeout {
		t.Fatal("timeout accepted")
	}
}
