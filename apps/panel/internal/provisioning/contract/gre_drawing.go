package contract

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract/sqlcgen"
	topology "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// GREDrawingProof builds proof for the exact Apply request after the active
// snapshot and both endpoint generations have been read over mTLS.
func GREDrawingProof(ctx context.Context, db sqlcgen.DBTX, transport *fleet.UserTransport, node uuid.UUID, request *wire.ApplyInboundsRequest) (*wire.GREProofBundle, error) {
	return greDrawingProof(ctx, db, transport, node, request, topology.GREApplyAdmitted)
}

func greDrawingProof(ctx context.Context, db sqlcgen.DBTX, transport *fleet.UserTransport, node uuid.UUID, request *wire.ApplyInboundsRequest, admitted func() bool) (*wire.GREProofBundle, error) {
	if request == nil || request.Chain == nil || len(request.Chain.GRETunnels) == 0 {
		return nil, nil
	}
	if admitted == nil || !admitted() {
		return nil, fmt.Errorf("GRE production apply is not admitted")
	}
	linkIDs := make([]uuid.UUID, 0, len(request.Chain.GRETunnels))
	for _, tunnel := range request.Chain.GRETunnels {
		linkID, err := uuid.Parse(tunnel.LinkID)
		if err != nil {
			return nil, fmt.Errorf("parse GRE drawing link: %w", err)
		}
		linkIDs = append(linkIDs, linkID)
	}
	proof, err := topology.ActiveGREDrawingProof(ctx, db, node, linkIDs, transport, time.Now)
	if err != nil {
		return nil, fmt.Errorf("read GRE drawing proof: %w", err)
	}
	body, err := json.Marshal(request)
	if err != nil {
		return nil, fmt.Errorf("encode GRE drawing request: %w", err)
	}
	digest := sha256.Sum256(body)
	proof.SHA256 = hex.EncodeToString(digest[:])
	if proof.ValidUntil.IsZero() || !time.Now().UTC().Before(proof.ValidUntil) || len(proof.Links) == 0 {
		return nil, fmt.Errorf("GRE drawing proof is no longer live")
	}
	localGeneration := proof.Links[0].Target.Generation
	if localGeneration == uuid.Nil {
		return nil, fmt.Errorf("GRE drawing proof has no local generation")
	}
	return &wire.GREProofBundle{NodeID: node, Generation: localGeneration, Drawing: &proof}, nil
}
