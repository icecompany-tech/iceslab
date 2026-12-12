package bindings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/bindings/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate"
	hostsqlc "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate/sqlcgen"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
)

type CreateDependencies interface {
	NodeName(context.Context, pgx.Tx, uuid.UUID) (string, bool, error)
	CheckNewBinding(context.Context, pgx.Tx, uuid.UUID, string, hostcreate.CoreProfile, int32, string) error
	EnqueueInboundSync(context.Context, pgx.Tx, uuid.UUID) error
}

type CreateWriter struct {
	pool *pgxpool.Pool
	deps CreateDependencies
}

func NewCreateWriter(pool *pgxpool.Pool, deps CreateDependencies) *CreateWriter {
	return &CreateWriter{pool: pool, deps: deps}
}

var (
	ErrProfileNotFound = errors.New("profile not found")
	ErrNodeNotFound    = errors.New("node not found")
)

type PortConflict struct {
	Port      int32
	Transport string
	Name      string
}

func (e *PortConflict) Error() string {
	return fmt.Sprintf("port %d/%s is already used by profile %q", e.Port, e.Transport, e.Name)
}

func (w *CreateWriter) Create(ctx context.Context, in CreateInput) (Binding, error) {
	if w == nil || w.pool == nil || w.deps == nil {
		return Binding{}, errors.New("binding creation is not configured")
	}
	var out Binding
	err := pgx.BeginTxFunc(ctx, w.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		profile, err := q.CreateProfile(ctx, in.ProfileID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrProfileNotFound
		}
		if err != nil {
			return fmt.Errorf("read profile: %w", err)
		}
		nodeName, found, err := w.deps.NodeName(ctx, tx, in.NodeID)
		if err != nil {
			return fmt.Errorf("read node: %w", err)
		}
		if !found {
			return ErrNodeNotFound
		}
		transport := bindingTransport(profile.Protocol, profile.Config, in.Overrides)
		if owner, err := q.BindingSocketOwner(ctx, sqlcgen.BindingSocketOwnerParams{NodeID: in.NodeID, Port: in.Port, Transport: transport}); err == nil {
			return &PortConflict{Port: in.Port, Transport: transport, Name: owner}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("check binding port: %w", err)
		}
		core := hostcreate.CoreProfile{Protocol: profile.Protocol, Engine: profile.Engine}
		if profile.AwgProtocol != nil {
			v := int(*profile.AwgProtocol)
			core.AWGProtocol = &v
		}
		if err := w.deps.CheckNewBinding(ctx, tx, in.NodeID, nodeName, core, in.Port, transport); err != nil {
			return fmt.Errorf("check binding: %w", err)
		}
		mergedConfig, err := mergedProfileConfig(profile.Config, in.Overrides)
		if err != nil {
			return err
		}
		held, err := hostsqlc.New(tx).OccupiedAdapters(ctx, hostsqlc.OccupiedAdaptersParams{NodeID: in.NodeID, Protocol: profile.Protocol})
		if err != nil {
			return fmt.Errorf("read occupied adapters: %w", err)
		}
		if err := hostcreate.CatalogGates(nodeName, in.ProfileID, hostsqlc.HostProfileRow{Protocol: profile.Protocol, Config: mergedConfig, Engine: profile.Engine, AwgProtocol: profile.AwgProtocol}, held); err != nil {
			return fmt.Errorf("check adapter gate: %w", err)
		}
		overrides := []byte("null")
		if in.Overrides != nil {
			overrides, err = json.Marshal(in.Overrides)
			if err != nil {
				return fmt.Errorf("encode overrides: %w", err)
			}
		}
		publicPort := in.PublicPort
		if publicPort != nil && *publicPort == in.Port {
			publicPort = nil
		}
		id, err := q.InsertBinding(ctx, sqlcgen.InsertBindingParams{ProfileID: in.ProfileID, NodeID: in.NodeID, Port: in.Port, PublicHost: in.PublicHost, PublicPort: publicPort, Overrides: overrides, Transport: transport, Enabled: in.Enabled})
		if errors.Is(err, pgx.ErrNoRows) {
			owner, e := q.BindingSocketOwner(ctx, sqlcgen.BindingSocketOwnerParams{NodeID: in.NodeID, Port: in.Port, Transport: transport})
			if e == nil {
				return &PortConflict{Port: in.Port, Transport: transport, Name: owner}
			}
			return fmt.Errorf("insert binding conflict: %w", err)
		}
		if err != nil {
			return fmt.Errorf("insert binding: %w", err)
		}
		if err := q.InsertDefaultHost(ctx, id); err != nil {
			return fmt.Errorf("insert default host: %w", err)
		}
		if err := w.deps.EnqueueInboundSync(ctx, tx, in.NodeID); err != nil {
			return fmt.Errorf("enqueue binding sync: %w", err)
		}
		row, err := q.BindingByID(ctx, id)
		if err != nil {
			return fmt.Errorf("read created binding: %w", err)
		}
		stored, err := toRow(sqlcgen.BindingByIDRow(row))
		if err != nil {
			return err
		}
		out = toBinding(stored, fleet.Facts{})
		return nil
	})
	if err != nil {
		return Binding{}, fmt.Errorf("create binding: %w", err)
	}
	return out, nil
}

func bindingTransport(protocol string, config []byte, overrides map[string]any) string {
	merged, err := mergedProfileConfig(config, overrides)
	if err != nil {
		return "tcp"
	}
	var base map[string]any
	_ = json.Unmarshal(merged, &base)
	network, _ := base["network"].(string)
	if (protocol == "xray" && network == "kcp") || protocol == "hysteria" || protocol == "amneziawg" || protocol == "tuic" {
		return "udp"
	}
	return "tcp"
}

func mergedProfileConfig(config []byte, overrides map[string]any) ([]byte, error) {
	var base map[string]any
	if err := json.Unmarshal(config, &base); err != nil || base == nil {
		return nil, errors.New("invalid stored profile configuration")
	}
	for key, value := range overrides {
		base[key] = value
	}
	merged, err := json.Marshal(base)
	if err != nil {
		return nil, fmt.Errorf("encode merged profile configuration: %w", err)
	}
	return merged, nil
}
