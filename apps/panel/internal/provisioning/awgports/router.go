package awgports

import (
	"context"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports/sqlcgen"
	"github.com/jackc/pgx/v5"
)

// RouterGrant includes the exact successful observation so a later read
// cannot substitute a different installation, even for the same port.
type RouterGrant struct {
	Application
	Transcript [32]byte
}

// LockRouterGrants returns the complete active set. The caller rechecks
// authority for every entry. Fail the entire read on inconsistent evidence.
func LockRouterGrants(ctx context.Context, tx pgx.Tx, device uuid.UUID) ([]RouterGrant, error) {
	if tx == nil || device == uuid.Nil {
		return nil, ErrChanged
	}
	rows, err := sqlcgen.New(tx).ListAWGRouterPorts(ctx, device)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, ErrChanged
	}
	grants := make([]RouterGrant, len(rows))
	for i, row := range rows {
		if !row.Confirmed || len(row.ActivationSha256) != 32 || [32]byte(row.ActivationSha256) == [32]byte{} {
			return nil, ErrChanged
		}
		a, err := decodeApplication(row.Proof, row.ID, device, row.Installation, row.Generation, row.RouteDigest, row.Intent, row.LeafSha256)
		if err != nil {
			return nil, err
		}
		grants[i] = RouterGrant{a, [32]byte(row.ActivationSha256)}
	}
	return grants, nil
}
