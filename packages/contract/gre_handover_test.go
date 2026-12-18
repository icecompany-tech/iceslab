package contract

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

func TestGREPredecessorWire(t *testing.T) {
	old := GREAdmittedIntent{GREIdentity: GREIdentity{Revision: "42"}}
	encode := func(intent GREAdmittedIntent) map[string]json.RawMessage {
		t.Helper()
		data, err := json.Marshal(intent)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		return fields
	}
	if _, present := encode(old)["predecessor"]; present {
		t.Fatal("ordinary intent serializes predecessor")
	}
	next := old
	next.Predecessor = &GREPredecessor{Revision: "41", AttemptID: uuid.New()}
	payload := encode(next)["predecessor"]
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil || len(fields) != 2 || fields["revision"] == nil || fields["attemptId"] == nil {
		t.Fatalf("predecessor has invalid wire shape: %v", err)
	}
	var decoded GREPredecessor
	if err := json.Unmarshal(payload, &decoded); err != nil || decoded != *next.Predecessor {
		t.Fatalf("predecessor round trip: %v", err)
	}
}
