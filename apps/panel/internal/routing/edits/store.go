package edits

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type PresetReferences interface {
	PresetUse(context.Context, pgx.Tx, uuid.UUID) (PresetUse, error)
	ClearDeletedPresetUsers(context.Context, pgx.Tx, uuid.UUID) error
}

type PolicyReferences interface {
	LivePolicyEntries(context.Context, pgx.Tx) ([]uuid.UUID, error)
	PolicyHolders(context.Context, pgx.Tx, uuid.UUID) ([]Cascade, error)
}

type OutboundReferences interface {
	OutboundDirections(context.Context, pgx.Tx, uuid.UUID) ([]Direction, error)
	OutboundRedrawNodes(context.Context, pgx.Tx, uuid.UUID) ([]uuid.UUID, error)
}

type Queue interface {
	EnqueueInboundSync(context.Context, pgx.Tx, uuid.UUID) error
}
