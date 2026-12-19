package contract

import (
	"time"

	"github.com/google/uuid"
)

const (
	GREControlPath    = "/gre/control"
	GREGenerationPath = "/gre/generation"
	GREIntentPath     = "/gre/intent"
	GREProofLifetime  = 30 * time.Second
)

type GREPhase string

const (
	GREPrepare   GREPhase = "prepare"
	GREProbe     GREPhase = "probe"
	GREActivate  GREPhase = "activate"
	GRERemove    GREPhase = "remove"
	GREPrepared  GREPhase = "prepared"
	GREProbed    GREPhase = "probed"
	GREActivated GREPhase = "activated"
	GRERemoved   GREPhase = "removed"
)

// GREGeneration identifies the registered node and current GRE process.
type GREGeneration struct {
	NodeID     uuid.UUID `json:"nodeId"`
	Generation uuid.UUID `json:"generation"`
}

// GREIdentity pins a command to an attempt and two agent boot generations.
// The receiver must verify NodeID and Generation against its own identity.
// The sender verifies ACK identity against the mTLS-authenticated endpoint.
type GREIdentity struct {
	LinkID         uuid.UUID `json:"linkId"`
	Revision       string    `json:"revision"`
	AttemptID      uuid.UUID `json:"attemptId"`
	NodeID         uuid.UUID `json:"nodeId"`
	PeerNodeID     uuid.UUID `json:"peerNodeId"`
	Generation     uuid.UUID `json:"generation"`
	PeerGeneration uuid.UUID `json:"peerGeneration"`
}

// GRECommand selects a phase of the intent previously admitted by the agent.
// The control request never accepts replacement material or lease deadlines.
type GRECommand struct {
	GREIdentity
	Command GREPhase `json:"command"`
}

// GREPredecessor binds a staged renewal to the currently serving attempt.
type GREPredecessor struct {
	Revision  string    `json:"revision"`
	AttemptID uuid.UUID `json:"attemptId"`
}

// GREAdmittedIntent describes the material and absolute lease cap that need
// independent admission before /gre/control can run a phase.
type GREAdmittedIntent struct {
	GREIdentity
	Material   ChainGRETunnel `json:"material"`
	ValidUntil time.Time      `json:"validUntil"`
	// RemoveOnly admits only remove. ValidUntil then bounds cleanup, and
	// refreshing that window cannot authorize a traffic lease.
	RemoveOnly  bool            `json:"removeOnly,omitempty"`
	Predecessor *GREPredecessor `json:"predecessor,omitempty"`
}

// GREACK is a local observation from the authenticated endpoint.
// ExpiresAt is required for prepared, probed and activated, and omitted
// for removed. A phase ACK never renews the command deadline.
type GREACK struct {
	GREIdentity
	Phase     GREPhase   `json:"phase"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
}
