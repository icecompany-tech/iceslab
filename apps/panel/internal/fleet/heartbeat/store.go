package heartbeat

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/heartbeat/sqlcgen"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var errIdentityMissing = errors.New("heartbeat identity missing")

func identityMissing(err error) bool {
	return errors.Is(err, errIdentityMissing) || errors.Is(err, pgx.ErrNoRows)
}

func New(pool *pgxpool.Pool) *Store {
	q := sqlcgen.New(pool)
	return &Store{lookup: func(ctx context.Context, id uuid.UUID) (sqlcgen.IdentityRow, error) {
		row, err := q.Identity(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return sqlcgen.IdentityRow{}, errIdentityMissing
		}
		if err != nil {
			return sqlcgen.IdentityRow{}, fmt.Errorf("read heartbeat identity: %w", err)
		}
		return row, nil
	}}
}
