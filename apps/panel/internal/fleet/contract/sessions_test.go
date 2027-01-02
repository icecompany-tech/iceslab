package contract

import (
	"bytes"
	"strings"
	"testing"
)

func TestValidateLiveSessionsEnvelope(t *testing.T) {
	for _, raw := range []string{
		`{}`, `null`, `{"complete":null,"rows":[]}`, `{"complete":true}`, `{"complete":true,"rows":null}`,
		`{"complete":true,"rows":[],"sources":null}`, `{"complete":true,"rows":[],"streams":null}`,
	} {
		if err := validateLiveSessionsEnvelope([]byte(raw)); err == nil {
			t.Errorf("accepted invalid envelope %s", raw)
		}
	}
	for _, raw := range []string{
		`{"complete":true,"rows":[]}`,
		`{"complete":false,"rows":[],"sources":[],"streams":[]}`,
		`{"complete":true,"rows":[],"ticket":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`,
	} {
		if err := validateLiveSessionsEnvelope([]byte(raw)); err != nil {
			t.Errorf("rejected valid envelope %s: %v", raw, err)
		}
	}
	for _, raw := range []string{
		`{"complete":true,"rows":[],"ticket":null}`,
		`{"complete":true,"rows":[],"ticket":""}`,
		`{"complete":true,"rows":[],"ticket":"not-a-ticket"}`,
		`{"complete":true,"rows":[],"ticket":1}`,
	} {
		if err := validateLiveSessionsEnvelope([]byte(raw)); err == nil {
			t.Errorf("accepted invalid ticket envelope %s", raw)
		}
	}
}

func TestReadRestartResult(t *testing.T) {
	var out RestartSessionResult
	if err := readRestartResult(bytes.NewReader([]byte(`{"restarted":true}`)), &out); err != nil || !out.Restarted {
		t.Fatal(err)
	}
	for _, raw := range []string{`{"restarted":true} trailing`} {
		if err := readRestartResult(bytes.NewReader([]byte(raw)), &out); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	payload := `{"restarted":true}`
	if err := readRestartResult(strings.NewReader(payload+strings.Repeat(" ", (1<<20)-len(payload))), &out); err != nil {
		t.Fatal(err)
	}
	if err := readRestartResult(strings.NewReader(payload+strings.Repeat(" ", (1<<20)-len(payload)+1)), &out); err == nil {
		t.Fatal("accepted oversized restart response")
	}
}
