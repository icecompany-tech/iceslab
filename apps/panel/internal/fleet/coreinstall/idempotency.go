package coreinstall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var (
	ErrInstallIDConflict = errors.New("core installation request id conflict")
	ErrInstallBusy       = errors.New("core installation busy")
)

// ExistingRequest is the stable subset needed to make a repeated requestId
// idempotent without exposing ticket material to the HTTP layer.
type ExistingRequest struct {
	ID     uuid.UUID
	NodeID uuid.UUID
	Engine string
	Intent json.RawMessage
	Status string
}

// FindRequest locks an existing request row. A nil result means the requestId
// is new. A mismatched node or intent is a Fastify-compatible conflict.
func FindRequest(ctx context.Context, tx pgx.Tx, requestID, nodeID uuid.UUID, intent json.RawMessage) (*ExistingRequest, error) {
	var row ExistingRequest
	err := tx.QueryRow(ctx, `SELECT id,node_id,engine,intent,status FROM node_core_installations WHERE id=$1 FOR UPDATE`, requestID).
		Scan(&row.ID, &row.NodeID, &row.Engine, &row.Intent, &row.Status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read core installation request: %w", err)
	}
	if row.NodeID != nodeID || !sameJSON(row.Intent, intent) {
		return nil, ErrInstallIDConflict
	}
	return &row, nil
}

// EnsureNodeAvailable serializes active installations per node. The caller
// must already hold the node row lock, so this check is race-free.
func EnsureNodeAvailable(ctx context.Context, tx pgx.Tx, nodeID uuid.UUID) error {
	var busy bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM node_core_installations WHERE node_id=$1 AND status IN ('queued','running'))`, nodeID).Scan(&busy); err != nil {
		return fmt.Errorf("check active core installation: %w", err)
	}
	if busy {
		return ErrInstallBusy
	}
	return nil
}

func sameJSON(a, b []byte) bool {
	var av, bv any
	if json.Unmarshal(a, &av) != nil || json.Unmarshal(b, &bv) != nil {
		return bytes.Equal(a, b)
	}
	return jsonEqualValue(av, bv)
}

func jsonEqualValue(a, b any) bool {
	aj, _ := json.Marshal(a)
	bj, _ := json.Marshal(b)
	return bytes.Equal(aj, bj)
}
