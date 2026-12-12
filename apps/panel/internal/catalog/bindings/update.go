package bindings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/bindings/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
)

// UpdateDependencies are the checks and durable side effect shared with host
// creation. Every callback receives the same transaction as the binding update.
type UpdateDependencies interface {
	NodeName(context.Context, pgx.Tx, uuid.UUID) (string, bool, error)
	CheckHostMovePort(context.Context, pgx.Tx, uuid.UUID, string, int32, string) error
	EnqueueInboundSync(context.Context, pgx.Tx, uuid.UUID) error
}

type UpdateWriter struct {
	pool *pgxpool.Pool
	deps UpdateDependencies
}

func NewUpdateWriter(pool *pgxpool.Pool, deps UpdateDependencies) *UpdateWriter {
	return &UpdateWriter{pool: pool, deps: deps}
}

func (w *UpdateWriter) Update(ctx context.Context, id uuid.UUID, in UpdateInput) (Binding, error) {
	if w == nil || w.pool == nil || w.deps == nil {
		return Binding{}, errors.New("binding update is not configured")
	}
	var out Binding
	err := pgx.BeginTxFunc(ctx, w.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		existing, err := q.BindingForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoRow
		}
		if err != nil {
			return fmt.Errorf("read binding for update: %w", err)
		}
		nodeName, found, err := w.deps.NodeName(ctx, tx, existing.NodeID)
		if err != nil {
			return fmt.Errorf("read node: %w", err)
		}
		if !found {
			return ErrNodeNotFound
		}

		nextPort := existing.Port
		if in.Port != nil {
			nextPort = *in.Port
		}
		nextOverrides, err := existingOverrides(existing.Overrides)
		if err != nil {
			return err
		}
		if in.OverridesSet {
			nextOverrides = in.Overrides
		}
		transport := bindingTransport(existing.Protocol, existing.Config, nextOverrides)
		if nextPort != existing.Port || transport != existing.Transport {
			owner, e := q.BindingSocketOwner(ctx, sqlcgen.BindingSocketOwnerParams{NodeID: existing.NodeID, Port: nextPort, Transport: transport})
			if e == nil {
				return &PortConflict{Port: nextPort, Transport: transport, Name: owner}
			}
			if !errors.Is(e, pgx.ErrNoRows) {
				return fmt.Errorf("check binding port: %w", e)
			}
		}
		mergedConfig, err := mergedProfileConfig(existing.Config, nextOverrides)
		if err != nil {
			return err
		}
		if err := hostcreate.CheckSingboxXrayFamilyWithOverrides(existing.Protocol, existing.Engine, mergedConfig, nextOverrides); err != nil {
			return fmt.Errorf("check binding config: %w", err)
		}
		if nextPort != existing.Port || transport != existing.Transport {
			if err := w.deps.CheckHostMovePort(ctx, tx, existing.NodeID, nodeName, nextPort, transport); err != nil {
				return fmt.Errorf("check destination port: %w", err)
			}
		}
		if in.OverridesSet && existing.Protocol == "mieru" {
			oldConfig := map[string]any{}
			if err := json.Unmarshal(existing.Config, &oldConfig); err != nil {
				return errors.New("invalid stored profile configuration")
			}
			nextConfig := map[string]any{}
			if err := json.Unmarshal(mergedConfig, &nextConfig); err != nil {
				return errors.New("invalid merged profile configuration")
			}
			oldAWG, nextAWG := existing.AwgProtocol, existing.AwgProtocol
			if err := hostcreate.CheckEditedSlot(ctx, tx, existing.NodeID, nodeName, existing.ID, nextOverrides,
				hostcreate.EditedAdapter{ID: existing.ProfileID, Protocol: existing.Protocol, Engine: existing.Engine, AWG: oldAWG, Config: oldConfig},
				hostcreate.EditedAdapter{ID: existing.ProfileID, Protocol: existing.Protocol, Engine: existing.Engine, AWG: nextAWG, Config: nextConfig}); err != nil {
				return fmt.Errorf("check adapter gate: %w", err)
			}
		}

		publicHost := existing.PublicHost
		if in.PublicHostSet {
			publicHost = in.PublicHost
		}
		publicPort := existing.PublicPort
		if in.PublicPortSet {
			publicPort = in.PublicPort
		} else if nextPort != existing.Port && existing.PublicPort != nil && *existing.PublicPort == existing.Port {
			publicPort = nil
		}
		if publicPort != nil && *publicPort == nextPort {
			publicPort = nil
		}
		overrides := existing.Overrides
		if in.OverridesSet {
			overrides = []byte("null")
			if in.Overrides != nil {
				overrides, err = json.Marshal(in.Overrides)
				if err != nil {
					return fmt.Errorf("encode overrides: %w", err)
				}
			}
		}
		enabled := existing.Enabled
		if in.Enabled != nil {
			enabled = *in.Enabled
		}
		linkChanged := nextPort != existing.Port || transport != existing.Transport || !sameStringPtr(existing.PublicHost, publicHost) || !sameIntPtr(existing.PublicPort, publicPort) || !sameJSON(existing.Overrides, overrides) || enabled != existing.Enabled
		if _, err := q.UpdateBinding(ctx, sqlcgen.UpdateBindingParams{ID: id, PortSet: in.Port != nil, Port: nextPort, PublicHostSet: in.PublicHostSet, PublicHost: publicHost, PublicPortSet: in.PublicPortSet || (nextPort != existing.Port && existing.PublicPort != nil && *existing.PublicPort == existing.Port), PublicPort: publicPort, OverridesSet: in.OverridesSet, Overrides: overrides, Transport: transport, EnabledSet: in.Enabled != nil, Enabled: enabled, LinkChanged: linkChanged}); err != nil {
			return fmt.Errorf("update binding row: %w", err)
		}
		if err := w.deps.EnqueueInboundSync(ctx, tx, existing.NodeID); err != nil {
			return fmt.Errorf("enqueue binding sync: %w", err)
		}
		row, err := q.BindingByID(ctx, id)
		if err != nil {
			return fmt.Errorf("read updated binding: %w", err)
		}
		stored, err := toRow(row)
		if err != nil {
			return err
		}
		out = toBinding(stored, fleet.Facts{})
		return nil
	})
	if err != nil {
		return Binding{}, fmt.Errorf("update binding: %w", err)
	}
	return out, nil
}

func existingOverrides(raw []byte) (map[string]any, error) {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return nil, errors.New("invalid stored binding overrides")
	}
	return out, nil
}

func sameStringPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func sameIntPtr(a, b *int32) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func sameJSON(a, b []byte) bool {
	aa, bb := bytes.TrimSpace(a), bytes.TrimSpace(b)
	if len(aa) == 0 || bytes.Equal(aa, []byte("null")) {
		return len(bb) == 0 || bytes.Equal(bb, []byte("null"))
	}
	if len(bb) == 0 || bytes.Equal(bb, []byte("null")) {
		return false
	}
	return bytes.Equal(aa, bb)
}
