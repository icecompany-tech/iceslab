package contract

import (
	"encoding/json"
	"errors"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// ErrPersonalSourceCapabilityUnknown is returned only when the saved health
// document cannot be interpreted. Callers must fail closed and never probe the
// node to fill this gap.
var ErrPersonalSourceCapabilityUnknown = errors.New("personal source capability is unknown")

func personalSourceCapability(raw []byte) bool {
	return sourceCapability(raw, wire.PersonalSourceCapability)
}

func sourceCapability(raw []byte, name string) bool {
	var document map[string]json.RawMessage
	if err := json.Unmarshal(raw, &document); err != nil || document == nil {
		return false
	}
	value, ok := document[name]
	if !ok {
		return false
	}
	var supported bool
	return json.Unmarshal(value, &supported) == nil && supported
}
