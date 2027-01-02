// Package personalsource provides the datastore types for the private grant lookup.
package personalsource

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess/sqlcgen"
)

// Tx is the database transaction that also contains the lease and inventory reads.
type Tx = pgx.Tx

// ReadIdentity returns the active subscriber's current Xray UUID.
func ReadIdentity(ctx context.Context, tx Tx, userID uuid.UUID, now time.Time) (uuid.UUID, bool, error) {
	id, err := sqlcgen.New(tx).ReadPersonalSourceIdentity(ctx, sqlcgen.ReadPersonalSourceIdentityParams{UserID: userID, AsOf: now})
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, nil
	}
	if err != nil {
		return uuid.Nil, false, errors.New("query active personal source identity failed")
	}
	return id, true, nil
}
