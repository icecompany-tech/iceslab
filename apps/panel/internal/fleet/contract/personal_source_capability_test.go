package contract

import (
	"encoding/json"
	"testing"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestPersonalSourceCapabilityUsesOnlyExplicitBooleanTrue(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want bool
	}{
		{name: "explicit true", raw: `{"personalSourceV1":true}`, want: true},
		{name: "false", raw: `{"personalSourceV1":false}`},
		{name: "missing", raw: `{"cores":[]}`},
		{name: "wrong type", raw: `{"personalSourceV1":"true"}`},
		{name: "malformed", raw: `{`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := personalSourceCapability([]byte(tt.raw)); got != tt.want {
				t.Fatalf("personal source capability = %t, want %t", got, tt.want)
			}
		})
	}
	if wire.PersonalSourceCapability != "personalSourceV1" {
		t.Fatalf("capability key = %q", wire.PersonalSourceCapability)
	}
}

func TestPollHealthInventoryPersistsPersonalSourceCapability(t *testing.T) {
	raw, err := (PollHealth{PersonalSourceV1: true}).inventory()
	if err != nil {
		t.Fatal(err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	var supported bool
	if err := json.Unmarshal(document[wire.PersonalSourceCapability], &supported); err != nil || !supported {
		t.Fatalf("inventory capability = %s", document[wire.PersonalSourceCapability])
	}
}
