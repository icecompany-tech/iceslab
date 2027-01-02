package server

import (
	"context"
	"crypto/sha256"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
	wire "github.com/icecompany-tech/iceslab/apps/node/internal/grewire"
)

type greDrawingAuthorizer func(context.Context, dto.ApplyInboundsRequest) (greDrawingLease, error)

type greDrawingLease struct {
	until  time.Time
	verify func(context.Context) error
}

// GREApplyAuthority independently authorizes the exact serialized Apply
// request and returns the authenticated activation of the other end.
type GREApplyAuthority interface {
	GREAuthority
	AuthorizeDrawing(context.Context, [sha256.Size]byte) (wire.GREDrawingProof, error)
}

// GREStartup is supplied by trusted process assembly. It has no runtime HTTP
// or environment toggle. The resolver binds proofs to the registered peer.
type GREStartup struct {
	StateDir      string
	Authority     GREAuthority
	compatible    bool
	multiProtocol bool
}

type GREAuthority interface {
	// Admit verifies the exact registered intent, returning the previous
	// revision for a withdrawal and zero for a normal intent.
	Admit(ctx context.Context, intent wire.GREAdmittedIntent) (withdraws uint64, err error)
	// PeerProof returns a live ACK obtained from the registered peer's mTLS
	// endpoint and the authoritative allocation for that end.
	PeerProof(ctx context.Context, peer wire.GREIdentity, phase wire.GREPhase) (wire.GREACK, wire.ChainGRETunnel, error)
}
