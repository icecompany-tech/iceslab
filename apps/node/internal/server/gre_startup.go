package server

import (
	"context"

	wire "github.com/icecompany-tech/iceslab/apps/node/internal/grewire"
)

// GREStartup is supplied by trusted process assembly. It has no runtime HTTP
// or environment toggle. The resolver binds proofs to the registered peer.
type GREStartup struct {
	StateDir  string
	Authority GREAuthority
}

type GREAuthority interface {
	// Admit verifies the exact registered intent, returning the previous
	// revision for a withdrawal and zero for a normal intent.
	Admit(ctx context.Context, intent wire.GREAdmittedIntent) (withdraws uint64, err error)
	// PeerProof returns a live ACK obtained from the registered peer's mTLS
	// endpoint and the authoritative allocation for that end.
	PeerProof(ctx context.Context, peer wire.GREIdentity, phase wire.GREPhase) (wire.GREACK, wire.ChainGRETunnel, error)
}
