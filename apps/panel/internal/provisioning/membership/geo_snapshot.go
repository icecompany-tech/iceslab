package membership

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	provisioning "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
)

type geoManifestReader interface {
	ByNames(context.Context, []string) ([]routing.GeoSet, error)
	Versions(context.Context, []uuid.UUID) (map[uuid.UUID]routing.VersionRef, error)
	FilesOf(context.Context, routing.GeoSet, routing.VersionRef, []string) ([]routing.GeoFile, error)
}

type geoManifestPins interface {
	GeoPins(context.Context, uuid.UUID, []uuid.UUID) (map[uuid.UUID]provisioning.Pin, error)
}

// resolveGeoManifest reads selected versions and files from one transaction.
// refs maps set name to the chain tags required by the node. An empty map is
// the explicit no-geo case and returns nil without touching SQL.
func resolveGeoManifest(ctx context.Context, tx pgx.Tx, node uuid.UUID, refs map[string][]string) (*routing.GeoManifest, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	if tx == nil || node == uuid.Nil {
		return nil, fmt.Errorf("resolve geo manifest: invalid snapshot")
	}
	sets := routing.NewGeoSets(nil).WithDB(tx)
	pins := provisioning.NewPins(tx)
	return resolveGeoManifestReaders(ctx, sets, pins, node, refs)
}

func resolveGeoManifestReaders(ctx context.Context, sets geoManifestReader, pins geoManifestPins, node uuid.UUID, refs map[string][]string) (*routing.GeoManifest, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	if sets == nil || pins == nil || node == uuid.Nil {
		return nil, fmt.Errorf("resolve geo manifest: invalid inputs")
	}
	names := make([]string, 0, len(refs))
	for name := range refs {
		if strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("resolve geo manifest: empty set")
		}
		names = append(names, name)
	}
	slices.Sort(names)
	all, err := sets.ByNames(ctx, names)
	if err != nil {
		return nil, fmt.Errorf("resolve geo sets: %w", err)
	}
	byName := make(map[string]routing.GeoSet, len(all))
	for _, set := range all {
		byName[set.Name] = set
	}
	manifestRefs := make([]routing.GeoManifestRef, 0, len(names))
	for _, name := range names {
		set, ok := byName[name]
		if !ok {
			return nil, fmt.Errorf("resolve geo set %q: not found", name)
		}
		var version *routing.VersionRef
		if !strings.HasPrefix(set.SourceType, "rule-") {
			pinned, err := pins.GeoPins(ctx, set.ID, []uuid.UUID{node})
			if err != nil {
				return nil, fmt.Errorf("resolve geo pin: %w", err)
			}
			if pin, ok := pinned[node]; ok {
				versions, err := sets.Versions(ctx, []uuid.UUID{pin.VersionID})
				if err != nil {
					return nil, fmt.Errorf("resolve pinned geo version: %w", err)
				}
				selected, ok := versions[pin.VersionID]
				if !ok {
					return nil, fmt.Errorf("resolve geo set %q: pinned version not found", name)
				}
				version = &selected
			}
		}
		if version == nil && set.Current != nil {
			current := routing.VersionRef{Version: set.Current.Version, Sha256: set.Current.Sha256, SizeBytes: set.Current.SizeBytes}
			version = &current
		}
		if version == nil {
			return nil, fmt.Errorf("resolve geo set %q: no selected version", name)
		}
		tags := slices.Clone(refs[name])
		slices.Sort(tags)
		manifestRefs = append(manifestRefs, routing.GeoManifestRef{Set: set, Version: version, ChainTags: tags})
	}
	manifest, err := routing.BuildGeoManifest(ctx, manifestRefs, func(ctx context.Context, ref routing.GeoManifestRef) ([]routing.GeoFile, error) {
		return sets.FilesOf(ctx, ref.Set, *ref.Version, ref.ChainTags)
	})
	if err != nil {
		return nil, fmt.Errorf("resolve geo files: %w", err)
	}
	return &manifest, nil
}
