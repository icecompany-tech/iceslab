package coreinstall

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/corereleases"
)

// BinaryCreateInput is the transaction-bound portion of a binary installation
// request. Readiness (including the agent architecture) is checked before this
// method and is fenced by Address while the node row is locked.
type BinaryCreateInput struct {
	RequestID, NodeID, OperatorID uuid.UUID
	Engine, Release, Arch         string
	Address                       string
	IssuedAt                      time.Time
}

type BinaryCreateResult struct {
	ID, NodeID      uuid.UUID
	Engine, Status  string
	Ticket          string
	ExpiresAt       time.Time
	ExpectedVersion string
	Existing        bool
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

func buildBinaryTicket(id, nodeID uuid.UUID, engine, arch string, selection corereleases.InstallSelection, issuedAt time.Time) (string, time.Time, error) {
	if id == uuid.Nil || nodeID == uuid.Nil || engine == "" || arch == "" || selection.URL == "" || selection.SHA256 == "" {
		return "", time.Time{}, errors.New("incomplete core installation ticket")
	}
	if issuedAt.IsZero() {
		issuedAt = time.Now().UTC()
	} else {
		issuedAt = issuedAt.UTC()
	}
	expiresAt := issuedAt.Add(15 * time.Minute)
	versions := map[string]any{selection.Engine: map[string]any{
		"version": selection.Version, "tag": selection.Tag, "repository": selection.Repository,
		"arch": selection.Arch, "url": selection.URL, "sha256": selection.SHA256,
	}}
	body := map[string]any{
		"purpose": "iceslab.core-install.v1", "id": id, "nodeId": nodeID, "engine": engine,
		"arch": arch, "issuedAt": issuedAt, "expiresAt": expiresAt, "coreVersions": versions,
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("encode core installation ticket: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), expiresAt, nil
}

// CreateBinary inserts a verified binary installation in one transaction.
// Repeating the same request ID returns the existing ticket; a different node
// or intent returns ErrInstallIDConflict. The caller is responsible for agent
// dispatch after commit.
func (s *Store) CreateBinary(ctx context.Context, nodes *fleet.Nodes, in BinaryCreateInput, resolver *corereleases.Store) (BinaryCreateResult, error) {
	if s == nil || s.db == nil || nodes == nil || resolver == nil || in.RequestID == uuid.Nil || in.NodeID == uuid.Nil || in.OperatorID == uuid.Nil || in.Engine == "" || in.Release == "" || in.Arch == "" {
		return BinaryCreateResult{}, errors.New("incomplete binary installation request")
	}
	intent, err := json.Marshal(map[string]string{"engine": in.Engine, "release": in.Release})
	if err != nil {
		return BinaryCreateResult{}, fmt.Errorf("encode binary installation intent: %w", err)
	}
	var out BinaryCreateResult
	err = pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if existing, err := FindRequest(ctx, tx, in.RequestID, in.NodeID, intent); err != nil {
			return fmt.Errorf("find binary installation request: %w", err)
		} else if existing != nil {
			if err := tx.QueryRow(ctx, `SELECT ticket,expires_at FROM node_core_installations WHERE id=$1`, in.RequestID).Scan(&out.Ticket, &out.ExpiresAt); err != nil {
				return fmt.Errorf("read existing binary installation: %w", err)
			}
			return nil
		}
		target, err := nodes.LockCoreInstallTarget(ctx, tx, in.NodeID, in.Address)
		if err != nil {
			return fmt.Errorf("lock core installation target: %w", err)
		}
		if err := EnsureNodeAvailable(ctx, tx, target.ID); err != nil {
			return fmt.Errorf("check node availability: %w", err)
		}
		selection, err := resolver.ResolveInstallSelection(ctx, tx, in.Engine, in.Release, in.Arch)
		if err != nil {
			return fmt.Errorf("resolve installation release: %w", err)
		}
		issuedAt := in.IssuedAt
		ticket, expiresAt, err := buildBinaryTicket(in.RequestID, target.ID, in.Engine, in.Arch, selection, issuedAt)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO node_core_installations(id,node_id,operator_id,engine,intent,ticket,expires_at,status,accepted) VALUES($1,$2,$3,$4,$5,$6,$7,'queued',false)`, in.RequestID, target.ID, in.OperatorID, in.Engine, intent, ticket, expiresAt); err != nil {
			return fmt.Errorf("insert core installation: %w", err)
		}
		out = BinaryCreateResult{ID: in.RequestID, NodeID: target.ID, Engine: in.Engine, Status: Queued, Ticket: ticket, ExpiresAt: expiresAt, ExpectedVersion: selection.Version}
		return nil
	})
	if err != nil {
		return BinaryCreateResult{}, fmt.Errorf("create binary installation transaction: %w", err)
	}
	if out.ID == uuid.Nil {
		out.ID, out.NodeID, out.Engine, out.Status, out.Existing = in.RequestID, in.NodeID, in.Engine, Queued, true
	}
	return out, nil
}

// CreateRecipe persists a validated immutable recipe ticket. Recipe artifacts
// are interpreted by the agent and therefore do not require a release asset.
func (s *Store) CreateRecipe(ctx context.Context, nodes *fleet.Nodes, in BinaryCreateInput, recipe json.RawMessage) (BinaryCreateResult, error) {
	if s == nil || s.db == nil || nodes == nil || len(recipe) == 0 || in.RequestID == uuid.Nil || in.NodeID == uuid.Nil || in.OperatorID == uuid.Nil || in.Engine == "" || in.Address == "" {
		return BinaryCreateResult{}, errors.New("incomplete recipe installation request")
	}
	intent, err := json.Marshal(map[string]any{"engine": in.Engine, "recipe": json.RawMessage(recipe)})
	if err != nil {
		return BinaryCreateResult{}, fmt.Errorf("encode recipe installation intent: %w", err)
	}
	var out BinaryCreateResult
	err = pgx.BeginTxFunc(ctx, s.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if existing, e := FindRequest(ctx, tx, in.RequestID, in.NodeID, intent); e != nil {
			return fmt.Errorf("find recipe installation request: %w", e)
		} else if existing != nil {
			if e := tx.QueryRow(ctx, `SELECT ticket,expires_at FROM node_core_installations WHERE id=$1`, in.RequestID).Scan(&out.Ticket, &out.ExpiresAt); e != nil {
				return fmt.Errorf("read existing recipe installation: %w", e)
			}
			return nil
		}
		target, e := nodes.LockCoreInstallTarget(ctx, tx, in.NodeID, in.Address)
		if e != nil {
			return fmt.Errorf("lock recipe installation target: %w", e)
		}
		if e = EnsureNodeAvailable(ctx, tx, target.ID); e != nil {
			return fmt.Errorf("check node availability: %w", e)
		}
		issued := in.IssuedAt.UTC()
		if issued.IsZero() {
			issued = time.Now().UTC()
		}
		expires := issued.Add(15 * time.Minute)
		body, e := json.Marshal(map[string]any{"purpose": "iceslab.core-install.v1", "id": in.RequestID, "nodeId": target.ID, "engine": in.Engine, "arch": in.Arch, "issuedAt": issued, "expiresAt": expires, "recipe": json.RawMessage(recipe)})
		if e != nil {
			return fmt.Errorf("encode recipe installation ticket: %w", e)
		}
		ticket := base64.RawURLEncoding.EncodeToString(body)
		if _, e = tx.Exec(ctx, `INSERT INTO node_core_installations(id,node_id,operator_id,engine,intent,ticket,expires_at,status,accepted) VALUES($1,$2,$3,$4,$5,$6,$7,'queued',false)`, in.RequestID, target.ID, in.OperatorID, in.Engine, intent, ticket, expires); e != nil {
			return fmt.Errorf("insert core installation: %w", e)
		}
		out = BinaryCreateResult{ID: in.RequestID, NodeID: target.ID, Engine: in.Engine, Status: Queued, Ticket: ticket, ExpiresAt: expires}
		return nil
	})
	if err != nil {
		return BinaryCreateResult{}, fmt.Errorf("create recipe installation transaction: %w", err)
	}
	if out.ID == uuid.Nil {
		out.ID, out.NodeID, out.Engine, out.Status, out.Existing = in.RequestID, in.NodeID, in.Engine, Queued, true
	}
	return out, nil
}
