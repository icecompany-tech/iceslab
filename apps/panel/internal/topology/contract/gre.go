package contract

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract/sqlcgen"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// ActiveGREEndpoint returns the endpoint material and earliest expiry of a verified live lease.
// Use the same database snapshot as the drawing's other inputs.
func ActiveGREEndpoint(ctx context.Context, db sqlcgen.DBTX, cascade, from, to, node uuid.UUID, tag int32, fromGeneration, toGeneration uuid.UUID, at time.Time) (wire.ChainGRETunnel, time.Time, error) {
	generations := cascades.GREGenerations{From: fromGeneration, To: toGeneration}
	material, expires, err := cascades.NewDBStore(db).ActiveGREEndpoint(ctx, cascade, from, to, node, tag, generations, at)
	if err != nil {
		return wire.ChainGRETunnel{}, time.Time{}, fmt.Errorf("read active GRE endpoint: %w", err)
	}
	return material, expires, nil
}

// ActiveGREDrawingProof exposes only the verified proof for the rendered GRE
// links through Topology's stable read boundary.
func ActiveGREDrawingProof(ctx context.Context, db sqlcgen.DBTX, node uuid.UUID, linkIDs []uuid.UUID, generations cascades.GREGenerationReader, now func() time.Time) (wire.GREDrawingProof, error) {
	proof, err := cascades.NewDBStore(db).ActiveGREDrawingProof(ctx, node, linkIDs, generations, now)
	if err != nil {
		return wire.GREDrawingProof{}, fmt.Errorf("read active GRE drawing proof: %w", err)
	}
	return proof, nil
}
