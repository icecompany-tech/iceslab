package cascades

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract/linkmaterial"
)

// TunnelNotFoundError is returned only when a caller requested a specific pair
// and that pair is not present. An all-tunnels rotation is a valid no-op.
type TunnelNotFoundError struct{ FromNodeID, ToNodeID uuid.UUID }

func (e *TunnelNotFoundError) Error() string {
	return fmt.Sprintf("cascade tunnel %s -> %s was not found", e.FromNodeID, e.ToNodeID)
}

type TunnelRotateWriter struct {
	db      *pgxpool.Pool
	effects TunnelRotateEffects
}

type rotateRequest struct {
	FromNodeID string `json:"fromNodeId"`
	ToNodeID   string `json:"toNodeId"`
}

func parseRotatePair(raw []byte) (*[2]uuid.UUID, error) {
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var body rotateRequest
	if err := dec.Decode(&body); err != nil {
		return nil, errors.New("invalid JSON body")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errors.New("invalid JSON body")
	}
	if (body.FromNodeID == "") != (body.ToNodeID == "") {
		return nil, errors.New("fromNodeId and toNodeId go together")
	}
	if body.FromNodeID == "" {
		return nil, nil
	}
	from, err := uuid.Parse(body.FromNodeID)
	if err != nil {
		return nil, errors.New("fromNodeId must be a UUID")
	}
	to, err := uuid.Parse(body.ToNodeID)
	if err != nil {
		return nil, errors.New("toNodeId must be a UUID")
	}
	return &[2]uuid.UUID{from, to}, nil
}

func NewTunnelRotateWriter(db *pgxpool.Pool, effects TunnelRotateEffects) *TunnelRotateWriter {
	return &TunnelRotateWriter{db: db, effects: effects}
}

// Rotate replaces only the opaque AWG credentials. The tunnel identity (row,
// pair, index and UDP port) remains stable, so a renderer can update both ends
// without moving the interface or changing firewall allocation.
func (w *TunnelRotateWriter) Rotate(ctx context.Context, id uuid.UUID, pair *[2]uuid.UUID) error {
	if w == nil || w.db == nil || id == uuid.Nil {
		return errors.New("invalid cascade tunnel rotation request")
	}
	if err := pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		if _, err := q.LockCascade(ctx, id); errors.Is(err, pgx.ErrNoRows) {
			return ErrNoRow
		} else if err != nil {
			return fmt.Errorf("lock cascade for tunnel rotation: %w", err)
		}
		type tunnel struct{ id, from, to uuid.UUID }
		var tunnels []tunnel
		if pair != nil {
			rows, err := q.CascadeTunnelsForRotatePair(ctx, sqlcgen.CascadeTunnelsForRotatePairParams{CascadeID: id, FromNodeID: pair[0], ToNodeID: pair[1]})
			if err != nil {
				return fmt.Errorf("read cascade tunnels to rotate: %w", err)
			}
			for _, row := range rows {
				tunnels = append(tunnels, tunnel{id: row.ID, from: row.FromNodeID, to: row.ToNodeID})
			}
		} else {
			rows, err := q.CascadeTunnelsForRotate(ctx, id)
			if err != nil {
				return fmt.Errorf("read cascade tunnels to rotate: %w", err)
			}
			for _, row := range rows {
				tunnels = append(tunnels, tunnel{id: row.ID, from: row.FromNodeID, to: row.ToNodeID})
			}
		}
		if pair != nil && len(tunnels) == 0 {
			return &TunnelNotFoundError{FromNodeID: pair[0], ToNodeID: pair[1]}
		}
		members := make(map[uuid.UUID]struct{}, len(tunnels)*2)
		for _, t := range tunnels {
			cred, err := linkmaterial.NewTunnelCred()
			if err != nil {
				return fmt.Errorf("issue cascade tunnel credentials: %w", err)
			}
			raw, err := json.Marshal(cred)
			if err != nil {
				return fmt.Errorf("encode cascade tunnel credentials: %w", err)
			}
			if err := q.UpdateTunnelConfig(ctx, sqlcgen.UpdateTunnelConfigParams{Config: raw, ID: t.id, CascadeID: id}); err != nil {
				return fmt.Errorf("save cascade tunnel credentials: %w", err)
			}
			members[t.from] = struct{}{}
			members[t.to] = struct{}{}
		}
		if w.effects != nil {
			nodes := make([]uuid.UUID, 0, len(members))
			for node := range members {
				nodes = append(nodes, node)
			}
			sort.Slice(nodes, func(i, j int) bool { return nodes[i].String() < nodes[j].String() })
			for _, node := range nodes {
				if err := w.effects.EnqueueInboundSync(ctx, tx, node); err != nil {
					return fmt.Errorf("enqueue rotated cascade tunnel sync: %w", err)
				}
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("rotate cascade tunnels transaction: %w", err)
	}
	return nil
}

// RegisterTunnelRotate exposes the explicit credential-rotation action.
func RegisterTunnelRotate(api huma.API, writer *TunnelRotateWriter, reader readService) {
	type item struct {
		ID string `path:"id"`
	}
	op := huma.Operation{OperationID: "rotateCascadeTunnels", Method: http.MethodPost, Path: "/api/cascades/{id}/tunnels/rotate", DefaultStatus: http.StatusOK, Tags: []string{"cascades"}}
	huma.Register(api, op, func(ctx context.Context, in *item) (*oneOutput, error) {
		id, refusal := httpjson.ParseUUID("id", in.ID)
		if refusal != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, refusal)
		}
		raw, _ := httpjson.ParsedJSON(ctx)
		pair, parseErr := parseRotatePair(raw)
		if parseErr != nil {
			return nil, httpjson.Refused(http.StatusBadRequest, kernel.Refuse("VALIDATION_ERROR", parseErr.Error()))
		}
		if err := writer.Rotate(ctx, id, pair); err != nil {
			var missing *TunnelNotFoundError
			if errors.As(err, &missing) {
				return nil, httpjson.Refused(http.StatusNotFound, kernel.Refuse("TUNNEL_NOT_FOUND", missing.Error()))
			}
			if errors.Is(err, ErrNoRow) {
				return nil, httpjson.MissingID("Cascade", in.ID)
			}
			return nil, fmt.Errorf("rotate cascade tunnels: %w", err)
		}
		c, err := reader.Get(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("read rotated cascade: %w", err)
		}
		return &oneOutput{Body: c}, nil
	})
}
