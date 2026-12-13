package contract

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract/sqlcgen"
)

type store struct{ queries *sqlcgen.Queries }

// NewHosts reads Catalog's tables.
func NewHosts(pool sqlcgen.DBTX) *Hosts { return &Hosts{store: &store{queries: sqlcgen.New(pool)}} }

func (s *store) hosts(ctx context.Context, f HostFilter) ([]Host, error) {
	rows, err := s.queries.Hosts(ctx, sqlcgen.HostsParams{BindingID: f.BindingID, ProfileID: f.ProfileID, NodeID: f.NodeID, HostID: f.HostID})
	if err != nil {
		return nil, fmt.Errorf("hosts: %w", err)
	}
	out := make([]Host, 0, len(rows))
	for _, r := range rows {
		out = append(out, Host{
			ID: r.ID, BindingID: r.BindingID, Remark: r.Remark, Priority: r.Priority, Enabled: r.Enabled,
			AddressOverride: r.AddressOverride, PortOverride: r.PortOverride, SniOverride: r.SniOverride,
			HostHeaderOverride: r.HostHeaderOverride, PathOverride: r.PathOverride, FingerprintOverride: r.FingerprintOverride,
			Alpn: r.Alpn, AllowInsecure: r.AllowInsecure, SecurityLayer: r.SecurityLayer, DisableForFormats: r.DisableForFormats,
			ServerDescription: r.ServerDescription, IsHidden: r.IsHidden, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
			LinkChangedAt: r.LinkChangedAt, NodeID: r.NodeID, ProfileID: r.ProfileID,
			BindingLinkChanged: r.BindingLinkChangedAt, ProfileLinkChanged: r.ProfileLinkChangedAt,
		})
	}
	return out, nil
}

// NewProfiles reads Catalog's tables.
func NewProfiles(pool *pgxpool.Pool) *Profiles {
	return &Profiles{store: &store{queries: sqlcgen.New(pool)}}
}

func (s *store) profiles(ctx context.Context, f ProfileFilter) ([]Profile, error) {
	rows, err := s.queries.Profiles(ctx, sqlcgen.ProfilesParams{Protocol: f.Protocol, ProfileID: f.ProfileID})
	if err != nil {
		return nil, fmt.Errorf("profiles: %w", err)
	}
	out := make([]Profile, 0, len(rows))
	for _, r := range rows {
		out = append(out, Profile{
			ID: r.ID, Name: r.Name, Protocol: r.Protocol, Engine: r.Engine, AwgProtocol: r.AwgProtocol,
			Description: r.Description, Config: r.Config, Enabled: r.Enabled, CreatedAt: r.CreatedAt,
			UpdatedAt: r.UpdatedAt, BindingCount: int(r.BindingCount),
		})
	}
	return out, nil
}

func (s *store) servingBindings(ctx context.Context, profile uuid.UUID) ([]ServingBinding, error) {
	rows, err := s.queries.ServingBindings(ctx, profile)
	if err != nil {
		return nil, fmt.Errorf("serving bindings: %w", err)
	}
	var out []ServingBinding
	at := map[uuid.UUID]int{}
	for _, r := range rows {
		i, ok := at[r.ID]
		if !ok {
			i = len(out)
			at[r.ID] = i
			out = append(out, ServingBinding{ID: r.ID, NodeID: r.NodeID})
		}
		if r.HostID != nil {
			out[i].Hosts = append(out[i].Hosts, *r.HostID)
		}
	}
	return out, nil
}

// NewPushed reads what the nodes are sent.
func NewPushed(db sqlcgen.DBTX) *Pushed { return &Pushed{store: &store{queries: sqlcgen.New(db)}} }

func (s *store) pushedBindings(ctx context.Context, node uuid.UUID) ([]PushedBinding, error) {
	rows, err := s.queries.PushedBindings(ctx, node)
	if err != nil {
		return nil, fmt.Errorf("pushed bindings: %w", err)
	}
	out := make([]PushedBinding, 0, len(rows))
	for _, r := range rows {
		out = append(out, PushedBinding{
			ID: r.ID, Port: r.Port, ProfileID: r.ProfileID, ProfileName: r.Name, Protocol: r.Protocol,
			Engine: r.Engine, AwgProtocol: r.AwgProtocol, Config: r.Config, Overrides: r.Overrides,
		})
	}
	return out, nil
}

func (s *store) hostsByEngine(ctx context.Context, nodes []uuid.UUID) (map[uuid.UUID]map[string]int, error) {
	rows, err := s.queries.HostsByEngine(ctx, nodes)
	if err != nil {
		return nil, fmt.Errorf("hosts by engine: %w", err)
	}
	out := map[uuid.UUID]map[string]int{}
	for _, r := range rows {
		if out[r.NodeID] == nil {
			out[r.NodeID] = map[string]int{}
		}
		out[r.NodeID][r.Protocol+"|"+EffectiveEngine(r.Protocol, r.Engine)] += int(r.Hosts)
	}
	return out, nil
}

// LockAWGProfileSubnet reads only the address pool of an enabled AWG profile
// and holds a row share lock in the caller's transaction.
func (p *Pushed) LockAWGProfileSubnet(ctx context.Context, profileID uuid.UUID, defaultSubnet string) (string, bool, error) {
	subnet, err := p.store.queries.LockAWGProfileSubnet(ctx, sqlcgen.LockAWGProfileSubnetParams{
		ProfileID: profileID, DefaultSubnet: defaultSubnet,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("lock AWG profile subnet: %w", err)
	}
	return subnet, true, nil
}

// DeleteNodeBindings runs in the retirement transaction after the cascade check.
func DeleteNodeBindings(ctx context.Context, tx pgx.Tx, node uuid.UUID) error {
	if err := sqlcgen.New(tx).DeleteNodeBindings(ctx, node); err != nil {
		return fmt.Errorf("delete node bindings: %w", err)
	}
	return nil
}

type PortBinding struct {
	Port            int
	Transport, Name string
}

func NodePortBindings(ctx context.Context, tx pgx.Tx, id uuid.UUID, port int32, except *uuid.UUID) ([]PortBinding, error) {
	rows, err := sqlcgen.New(tx).NodePortBindings(ctx, sqlcgen.NodePortBindingsParams{NodeID: id, Port: port, ExceptID: except})
	if err != nil {
		return nil, fmt.Errorf("read profile port bindings: %w", err)
	}
	out := make([]PortBinding, len(rows))
	for i, r := range rows {
		out[i] = PortBinding{Port: int(r.Port), Transport: r.Transport, Name: r.Name}
	}
	return out, nil
}
