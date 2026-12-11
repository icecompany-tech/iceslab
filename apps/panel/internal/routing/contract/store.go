package contract

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract/sqlcgen"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/namedoutbounds"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/routepolicies"
)

// NamedOutbounds reads the outbounds: List(ctx) and Get(ctx, id).
func NamedOutbounds(db sqlcgen.DBTX) *namedoutbounds.Service {
	return namedoutbounds.New(namedoutbounds.NewDBStore(db))
}

// RoutePolicies reads the route policies: List(ctx), by band.
func RoutePolicies(db sqlcgen.DBTX) *routepolicies.Service {
	return routepolicies.New(routepolicies.NewDBStore(db))
}

type presetStore struct{ queries *sqlcgen.Queries }

// NewPresets reads the own presets.
func NewPresets(db sqlcgen.DBTX) *Presets {
	return &Presets{store: &presetStore{queries: sqlcgen.New(db)}}
}

func (s *presetStore) names(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	rows, err := s.queries.PresetNames(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("preset names: %w", err)
	}
	out := make(map[uuid.UUID]string, len(rows))
	for _, r := range rows {
		out[r.ID] = r.Name
	}
	return out, nil
}

type geoStore struct{ queries *sqlcgen.Queries }

// NewGeoSets reads the geo sets, their versions and their files.
func NewGeoSets(pool *pgxpool.Pool) *GeoSets {
	return &GeoSets{
		store:    &geoStore{queries: sqlcgen.New(pool)},
		geoCache: &geoCache{parsed: newContentCache[parsedFile](4), built: newContentCache[*builtRuleSet](512)},
	}
}

// WithDB uses the caller's snapshot and shares only immutable content across requests.
func (g *GeoSets) WithDB(db sqlcgen.DBTX) *GeoSets {
	return &GeoSets{store: &geoStore{queries: sqlcgen.New(db)}, geoCache: g.geoCache}
}

func (s *geoStore) sets(ctx context.Context, id *uuid.UUID, nodeNames []string) ([]GeoSet, error) {
	rows, err := s.queries.GeoSets(ctx, sqlcgen.GeoSetsParams{ID: id, NodeNames: nodeNames})
	if err != nil {
		return nil, fmt.Errorf("geo sets: %w", err)
	}
	out := make([]GeoSet, 0, len(rows))
	for _, r := range rows {
		g := GeoSet{
			ID: r.ID, Name: r.Name, Kind: r.Kind, SourceType: r.SourceType, SourceTag: r.SourceTag, URL: r.Url,
			Sha256Source: r.Sha256Source, RefreshHours: r.RefreshHours, Filename: r.Filename, Format: r.Format,
			Status: r.Status, CheckedAt: r.CheckedAt, Error: r.Error, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
		}
		if r.HasCurrent {
			g.Current = &GeoVersion{
				Version: *r.Version, Sha256: *r.Sha256, SourceSha256: *r.SourceSha256, SizeBytes: *r.SizeBytes,
				FetchedAt: *r.FetchedAt, Tags: tagsOf(r.Tags),
			}
		}
		out = append(out, g)
	}
	return out, nil
}

func (s *geoStore) blob(ctx context.Context, sha string) ([]byte, error) {
	rows, err := s.queries.GeoBlob(ctx, sha)
	if err != nil {
		return nil, fmt.Errorf("geo blob: %w", err)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("geo blob %s: none", sha)
	}
	return rows[0], nil
}

func (s *geoStore) versions(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]VersionRef, error) {
	rows, err := s.queries.GeoVersions(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("geo versions: %w", err)
	}
	out := make(map[uuid.UUID]VersionRef, len(rows))
	for _, r := range rows {
		out[r.ID] = VersionRef{Version: r.Version, Sha256: r.Sha256, SizeBytes: r.SizeBytes}
	}
	return out, nil
}

// NewOutbounds reads the named outbounds for a render.
func NewOutbounds(db sqlcgen.DBTX) *Outbounds {
	return &Outbounds{store: &geoStore{queries: sqlcgen.New(db)}}
}

// LockOutboundTypes holds the requested outbound types stable while the caller
// adds references to them. Only the types and IDs are read.
func LockOutboundTypes(ctx context.Context, tx pgx.Tx, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	rows, err := sqlcgen.New(tx).LockOutboundTypes(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("lock named outbound types: %w", err)
	}
	types := make(map[uuid.UUID]string, len(rows))
	for _, row := range rows {
		types[row.ID] = row.Type
	}
	return types, nil
}

func (s *geoStore) outboundsByID(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]RawOutbound, error) {
	rows, err := s.queries.OutboundsByID(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("outbounds: %w", err)
	}
	out := make(map[uuid.UUID]RawOutbound, len(rows))
	for _, r := range rows {
		out[r.ID] = RawOutbound{Type: r.Type, Config: r.Config}
	}
	return out, nil
}
