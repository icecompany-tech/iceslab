package corereleases

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/corereleases/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodecreate"
)

// InstallSelection is the verified artifact selected for an agent install.
// Callers must not construct this from the presentation catalog: URL and SHA
// are populated only after the stored release has passed the same visibility
// and asset checks used by the operator catalog.
type InstallSelection struct {
	Engine     string
	Version    string
	Tag        string
	Repository string
	Arch       string
	URL        string
	SHA256     string
}

// InstallSelectionError is a stable refusal suitable for the node-create API.
type InstallSelectionError struct {
	Code string
}

func (e *InstallSelectionError) Error() string { return e.Code }

func selectionRefusal(code string) error { return &InstallSelectionError{Code: code} }

// ResolveInstallSelection resolves one binary release inside the caller's
// transaction. The transaction is intentional: a creator can lock its node,
// resolve the catalog and insert a ticket without observing a half-written
// catalog policy. It returns no selection for recipes (those are resolved by
// the recipe owner, not the release catalog).
func (s *Store) ResolveInstallSelection(ctx context.Context, tx pgx.Tx, engine, release, arch string) (InstallSelection, error) {
	if tx == nil || engine == "" || release == "" || !containsArch(arch) {
		return InstallSelection{}, selectionRefusal("RELEASE_UNAVAILABLE")
	}
	q := sqlcgen.New(tx)
	if engine == "hysteria" {
		return resolveHysteria(ctx, q, engine, release, arch)
	}
	e, err := lookup(ctx, q, engine)
	if err != nil {
		return InstallSelection{}, err
	}
	state, err := stateOf(ctx, q, e)
	if err != nil {
		return InstallSelection{}, err
	}
	for _, v := range state.Versions {
		if v.Version != release && v.Tag != release {
			continue
		}
		for _, a := range v.Assets {
			if a.Arch != arch {
				continue
			}
			url := a.URL
			if url == "" {
				url = nodecreate.ArtifactURL(textOr(v.Repository, ""), v.Tag, a.File, "")
			}
			if !a.Verified || url == "" || a.SHA == nil || *a.SHA == "" {
				return InstallSelection{}, selectionRefusal("ARTIFACT_URL_REQUIRED")
			}
			return InstallSelection{Engine: engine, Version: v.Version, Tag: v.Tag, Repository: textOr(v.Repository, ""), Arch: arch, URL: url, SHA256: *a.SHA}, nil
		}
		return InstallSelection{}, selectionRefusal("ARTIFACT_URL_REQUIRED")
	}
	return InstallSelection{}, selectionRefusal("RELEASE_UNAVAILABLE")
}

func resolveHysteria(ctx context.Context, q *sqlcgen.Queries, engine, release, arch string) (InstallSelection, error) {
	rows, err := q.HysteriaReleases(ctx)
	if err != nil {
		return InstallSelection{}, fmt.Errorf("read Hysteria releases: %w", err)
	}
	for _, row := range rows {
		if row.Label != release && row.Version != release {
			continue
		}
		if !row.Published || !allowed(engine, row.Version) {
			return InstallSelection{}, selectionRefusal("RELEASE_UNAVAILABLE")
		}
		assets, err := hyAssets(row)
		if err != nil {
			return InstallSelection{}, err
		}
		for _, raw := range assets {
			if raw["arch"] != arch {
				continue
			}
			url, _ := raw["url"].(string)
			sha, _ := raw["sha256"].(string)
			if url == "" || sha == "" || raw["verified"] != true {
				return InstallSelection{}, selectionRefusal("ARTIFACT_URL_REQUIRED")
			}
			return InstallSelection{Engine: engine, Version: row.Version, Tag: textOr(row.Tag, ""), Repository: textOr(row.Repository, ""), Arch: arch, URL: url, SHA256: sha}, nil
		}
		return InstallSelection{}, selectionRefusal("ARTIFACT_URL_REQUIRED")
	}
	return InstallSelection{}, selectionRefusal("RELEASE_UNAVAILABLE")
}

func containsArch(arch string) bool {
	for _, a := range arches {
		if a == arch {
			return true
		}
	}
	return false
}

