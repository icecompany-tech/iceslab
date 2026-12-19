// Package nodecreate owns the Fleet write for a newly registered node.
package nodecreate

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
)

// Result stays inside the operator API. The existing public mapper projects Node.
type Result struct {
	Node      fleet.NodeRow
	Materials Materials
}
type Materials struct {
	CABootstrapped bool
	Payload        string
	Bootstrap      Bootstrap
}
type Bootstrap struct {
	Token       string
	ExpiresAt   time.Time
	Command     string
	PayloadOnly bool
}

// MaterialRequest is transient. Never include it in logs or queue arguments.
type MaterialRequest struct {
	NodeID                               uuid.UUID
	Name, Address, PanelURL              string
	HeartbeatSecret                      []byte
	IntendedEngines                      []string
	Hardening, CoreVersions, CoreRecipes json.RawMessage // normalized hardening, resolved releases and unwrapped selections
}

// Refusal carries the public Fastify reason. Field identifies the clash/engine field.
// For a unique clash the HTTP adapter may echo the original input in its message.
type Refusal struct {
	Code, Field, Message string
	Problems             []string
}

func (r *Refusal) Error() string { return r.Code }
