package coreinstall

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
)

var (
	ErrInstallIDConflict = errors.New("core installation request id conflict")
	ErrInstallBusy       = errors.New("core installation busy")
)

// ExistingRequest is the stable subset needed to make a repeated requestId
// idempotent without exposing ticket material to the HTTP layer.
type ExistingRequest struct {
	ID     uuid.UUID
	NodeID uuid.UUID
	Engine string
	Intent json.RawMessage
	Status string
}

func sameJSON(a, b []byte) bool {
	var av, bv any
	if json.Unmarshal(a, &av) != nil || json.Unmarshal(b, &bv) != nil {
		return bytes.Equal(a, b)
	}
	return jsonEqualValue(av, bv)
}

func jsonEqualValue(a, b any) bool {
	aj, _ := json.Marshal(a)
	bj, _ := json.Marshal(b)
	return bytes.Equal(aj, bj)
}
