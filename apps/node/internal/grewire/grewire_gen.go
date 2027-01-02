// Code generated from packages/contract/gre.go and packages/contract/gre_proof.go
// for the standalone NODE module. DO NOT EDIT by hand; update the source
// contract and the parity test together.
package grewire

import (
	"time"

	"github.com/google/uuid"
)

const (
	GREControlPath    = "/gre/control"
	GREGenerationPath = "/gre/generation"
	GREIntentPath     = "/gre/intent"
	GREProofPath      = "/gre/proof"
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

type ChainGRETunnel struct {
	LinkID         string `json:"linkId"`
	Revision       string `json:"revision"`
	Iface          string `json:"iface"`
	LocalOuter     string `json:"localOuter"`
	RemoteOuter    string `json:"remoteOuter"`
	LocalInnerCIDR string `json:"localInnerCidr"`
	RemoteInner    string `json:"remoteInner"`
	MTU            int    `json:"mtu"`
}

type GREGeneration struct {
	NodeID     uuid.UUID `json:"nodeId"`
	Generation uuid.UUID `json:"generation"`
}

type GREIdentity struct {
	LinkID         uuid.UUID `json:"linkId"`
	Revision       string    `json:"revision"`
	AttemptID      uuid.UUID `json:"attemptId"`
	NodeID         uuid.UUID `json:"nodeId"`
	PeerNodeID     uuid.UUID `json:"peerNodeId"`
	Generation     uuid.UUID `json:"generation"`
	PeerGeneration uuid.UUID `json:"peerGeneration"`
}

type GRECommand struct {
	GREIdentity
	Command GREPhase `json:"command"`
}

type GREAdmittedIntent struct {
	GREIdentity
	Material    ChainGRETunnel  `json:"material"`
	ValidUntil  time.Time       `json:"validUntil"`
	RemoveOnly  bool            `json:"removeOnly,omitempty"`
	Predecessor *GREPredecessor `json:"predecessor,omitempty"`
}

type GREPredecessor struct {
	Revision  string    `json:"revision"`
	AttemptID uuid.UUID `json:"attemptId"`
}

type GREACK struct {
	GREIdentity
	Phase     GREPhase   `json:"phase"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
}

type GREProofBundle struct {
	NodeID     uuid.UUID        `json:"nodeId"`
	Generation uuid.UUID        `json:"generation"`
	Intents    []GREIntentProof `json:"intents,omitempty"`
	Peers      []GREPeerProof   `json:"peers,omitempty"`
	Drawing    *GREDrawingProof `json:"drawing,omitempty"`
}

type GREIntentProof struct {
	Intent    GREAdmittedIntent `json:"intent"`
	Withdraws string            `json:"withdraws,omitempty"`
}

type GREPeerProof struct {
	Target   GREIdentity    `json:"target"`
	ACK      GREACK         `json:"ack"`
	Material ChainGRETunnel `json:"material"`
}

type GREDrawingProof struct {
	SHA256     string                `json:"sha256"`
	ValidUntil time.Time             `json:"validUntil"`
	Links      []GREDrawingLinkProof `json:"links"`
}

type GREDrawingLinkProof struct {
	Target   GREIdentity `json:"target"`
	Peer     GREACK      `json:"peer"`
	Terminal bool        `json:"terminal,omitempty"`
}
