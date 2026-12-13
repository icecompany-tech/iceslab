package contract

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/render"
)

// MissingNodeChainSecret limits on-demand initialization to the delivery target.
func MissingNodeChainSecret(err error, node uuid.UUID) bool {
	var missing *render.MaterialMissing
	return errors.As(err, &missing) && missing.Node == node && missing.Material == "chain_secret"
}

// EnsureNodeChainSecret preserves the first writer's secret and never revives a deleted node.
func EnsureNodeChainSecret(ctx context.Context, conn *pgxpool.Conn, node uuid.UUID) error {
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return fmt.Errorf("generate node chain secret: %w", err)
	}
	_, err := conn.Exec(ctx, "UPDATE nodes SET chain_secret=$2 WHERE id=$1 AND chain_secret IS NULL AND deleted_at IS NULL", node, secret[:])
	if err != nil {
		return fmt.Errorf("store node chain secret: %w", err)
	}
	return nil
}
