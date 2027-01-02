package contract

import (
	"time"

	"github.com/google/uuid"
)

// GREProofPath accepts only the registered PANEL client over the agent's
// pinned mTLS channel. A successful delivery has no network side effects.
const GREProofPath = "/gre/proof"

// GREProofBundle delivers a snapshot of evidence for one target agent boot.
// Intents and peer proofs may cover different links in the same request.
type GREProofBundle struct {
	NodeID     uuid.UUID        `json:"nodeId"`
	Generation uuid.UUID        `json:"generation"`
	Intents    []GREIntentProof `json:"intents,omitempty"`
	Peers      []GREPeerProof   `json:"peers,omitempty"`
	Drawing    *GREDrawingProof `json:"drawing,omitempty"`
}

// GREIntentProof binds the entire material and its lease to the admission.
// Withdraws is a canonical decimal revision and is required only for remove.
type GREIntentProof struct {
	Intent    GREAdmittedIntent `json:"intent"`
	Withdraws string            `json:"withdraws,omitempty"`
}

// GREPeerProof carries a prepared or probed ACK obtained by PANEL over mTLS
// from the registered endpoint. Target is local; ACK has the mirrored identity.
type GREPeerProof struct {
	Target   GREIdentity    `json:"target"`
	ACK      GREACK         `json:"ack"`
	Material ChainGRETunnel `json:"material"`
}

// GREDrawingProof binds one complete Apply request digest to an exact set of
// links on the target agent. SHA256 is lowercase hexadecimal.
type GREDrawingProof struct {
	SHA256     string                `json:"sha256"`
	ValidUntil time.Time             `json:"validUntil"`
	Links      []GREDrawingLinkProof `json:"links"`
}

// Peer is the registered other end's activated ACK. Terminal distinguishes
// an authorized exit from forwarding over this inter-node link.
type GREDrawingLinkProof struct {
	Target   GREIdentity `json:"target"`
	Peer     GREACK      `json:"peer"`
	Terminal bool        `json:"terminal,omitempty"`
}
