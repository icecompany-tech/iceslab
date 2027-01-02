package cascades

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/input"
)

// TopologyMaterialRequest is the boundary between topology validation and the
// owner that mints link credentials. It contains no client-provided secrets.
// The issuer must run inside the caller's transaction and return immutable
// configs for cascade_links/cascade_tunnels.
type TopologyMaterialRequest struct {
	CascadeID        uuid.UUID
	Mode             string
	Enabled          bool
	EntryPolicyID    *uuid.UUID
	Positions        []input.Position
	Directions       []input.Direction
	DirectionPlans   []DirectionPlan
	nextDirectionTag int32 // update cursor, including retired directions
	Hops             []input.Hop
}

// TopologyMaterials are server-generated credentials/config fragments. They
// are intentionally opaque to the HTTP layer and must never be logged.
type TopologyMaterials struct {
	Hops  []HopMaterial
	Links []LinkMaterial
	// Existing tunnels that still match are kept in place. Tunnels contains
	// inserts, which must follow deletion of DroppedTunnelIDs.
	Tunnels          []TunnelMaterial
	DroppedTunnelIDs []uuid.UUID
}

type HopMaterial struct {
	NodeID   uuid.UUID
	Position int
	Config   json.RawMessage
}

type LinkMaterial struct {
	FromNodeID, ToNodeID uuid.UUID
	DirectionTag         int
	Protocol             string
	Port                 int
	Config               json.RawMessage
}

type TunnelMaterial struct {
	FromNodeID, ToNodeID uuid.UUID
	Index, Port          int
	Config               json.RawMessage
}

// MaterialIssuer issues credentials for a resolved topology. On update the
// caller must hold the cascade lock and call Issue with the old topology and
// material rows still visible so compatible credentials can be retained.
// Engine admission and receiving port checks belong to the writer's gates.
// Implementations must not perform network I/O or commit the transaction.
type MaterialIssuer interface {
	Issue(context.Context, cascadeTx, TopologyMaterialRequest) (TopologyMaterials, error)
}

// WriteEffects is the post-row side of a topology write. Effects are queued in
// the same transaction; the caller publishes no external event before commit.
type WriteEffects interface {
	EnqueueInboundSync(context.Context, cascadeTx, uuid.UUID) error
}

// TunnelRotateEffects is the post-commit side of an explicit tunnel rotation.
// It is kept separate from topology writes so rotating credentials cannot be
// confused with a normal cascade edit (which deliberately preserves them).
type TunnelRotateEffects interface {
	EnqueueInboundSync(context.Context, cascadeTx, uuid.UUID) error
}

// TopologyGates owns cross-domain checks (node existence, core admission,
// policy conflicts and port/cascade exclusivity). It runs in the writer
// transaction before any topology row is inserted.
type TopologyGates interface {
	Validate(context.Context, cascadeTx, TopologyMaterialRequest) error
}

// WriterDependencies are the explicit seams needed by the future cascade
// writer. Keeping them here prevents a writer from reaching into Fleet or
// provisioning tables through unowned SQL.
type WriterDependencies struct {
	Gates             TopologyGates
	Materials         MaterialIssuer
	Effects           WriteEffects
	ManagedDirections func(context.Context, cascadeTx, uuid.UUID) ([]uuid.UUID, error)
	RegionalExit      func(context.Context, cascadeTx, uuid.UUID, uuid.UUID, uuid.UUID, bool) (RegionEvidence, bool, error)
	RecordRegion      func(context.Context, cascadeTx, Row, RegionPoolPlan) error
	ClaimRegion       func(context.Context, cascadeTx, uuid.UUID, uuid.UUID, uuid.UUID) error
}

// Writer persists operator changes and their inbound-sync jobs together.
type Writer struct {
	db   *cascadePool
	deps WriterDependencies
}

func NewWriter(db *cascadePool, deps WriterDependencies) *Writer {
	if deps.Materials == nil {
		deps.Materials = StoredMaterialIssuer{}
	}
	if deps.Gates == nil {
		deps.Gates = BasicGates{}
	}
	return &Writer{db: db, deps: deps}
}
