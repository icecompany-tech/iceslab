package corereleases

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/corereleases/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodecreate"
)

// InstallSelection is the verified artifact selected for an agent install.
// File, URL and SHA256 come from the same verified catalog asset.
type InstallSelection struct {
	Engine     string
	Version    string
	Tag        string
	Repository string
	Arch       string
	File       string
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
func (s *Store) ResolveInstallSelection(ctx context.Context, tx installTx, engine, release, arch string) (InstallSelection, error) {
	if tx == nil || engine == "" || release == "" || !containsArch(arch) {
		return InstallSelection{}, selectionRefusal("RELEASE_UNAVAILABLE")
	}
	q := sqlcgen.New(tx)
	if engine == "hysteria" {
		return resolveHysteria(ctx, q, release, arch)
	}
	catalogID := engine
	if source, version, explicit := strings.Cut(release, "@"); explicit {
		catalogID, release = source, version
	}
	e, err := lookup(ctx, q, catalogID)
	if err != nil {
		return InstallSelection{}, err
	}
	if e.Adapter != engine {
		return InstallSelection{}, selectionRefusal("RELEASE_UNAVAILABLE")
	}
	state, err := stateOf(ctx, q, e)
	if err != nil {
		return InstallSelection{}, err
	}
	return selectManagedInstall(state, release, arch)
}

func selectManagedInstall(state mState, release, arch string) (InstallSelection, error) {
	match := slices.IndexFunc(state.Versions, func(v mVersion) bool { return v.Version == release })
	if match < 0 {
		for i, v := range state.Versions {
			if v.Tag != release {
				continue
			}
			if match >= 0 {
				return InstallSelection{}, selectionRefusal("RELEASE_UNAVAILABLE")
			}
			match = i
		}
	}
	if match < 0 {
		return InstallSelection{}, selectionRefusal("RELEASE_UNAVAILABLE")
	}
	v := state.Versions[match]
	if !v.Compatible || v.Visibility == "hidden" || !slices.Contains(v.Visible, arch) {
		return InstallSelection{}, selectionRefusal("RELEASE_UNAVAILABLE")
	}
	for _, a := range v.Assets {
		if a.Arch != arch {
			continue
		}
		repo := textOr(v.Repository, "")
		url := a.URL
		if url == "" {
			url = nodecreate.ArtifactURL(repo, v.Tag, a.File, "")
		}
		if !a.Verified || a.SHA == nil {
			return InstallSelection{}, selectionRefusal("ARTIFACT_URL_REQUIRED")
		}
		return installArtifact(state.Entry.Adapter, v.Version, v.Tag, repo, arch, a.File, url, *a.SHA)
	}
	return InstallSelection{}, selectionRefusal("ARTIFACT_URL_REQUIRED")
}

func resolveHysteria(ctx context.Context, q *sqlcgen.Queries, release, arch string) (InstallSelection, error) {
	rows, err := q.HysteriaReleases(ctx)
	if err != nil {
		return InstallSelection{}, fmt.Errorf("read Hysteria releases: %w", err)
	}
	return selectHysteriaInstall(rows, release, arch)
}

func selectHysteriaInstall(rows []sqlcgen.HysteriaReleasesRow, label, arch string) (InstallSelection, error) {
	const engine = "hysteria"
	for _, r := range static.Manifest[engine].Releases {
		if r.Version != label {
			continue
		}
		if hysteriaLabelConflicts(rows)[label] || !allowed(engine, r.Version) {
			return InstallSelection{}, selectionRefusal("RELEASE_UNAVAILABLE")
		}
		asset, ok := r.Assets[arch]
		if !ok {
			return InstallSelection{}, selectionRefusal("ARTIFACT_URL_REQUIRED")
		}
		repo := r.Repo
		if repo == "" {
			repo = "apernet/hysteria"
		}
		url := nodecreate.ArtifactURL(repo, r.Tag, asset.File, "")
		return installArtifact(engine, r.Version, r.Tag, repo, arch, asset.File, url, asset.Sha)
	}
	match := slices.IndexFunc(rows, func(v sqlcgen.HysteriaReleasesRow) bool { return v.Label == label })
	if match < 0 {
		for i, r := range rows {
			if r.Version != label {
				continue
			}
			if match >= 0 {
				return InstallSelection{}, selectionRefusal("RELEASE_UNAVAILABLE")
			}
			match = i
		}
	}
	if match < 0 {
		return InstallSelection{}, selectionRefusal("RELEASE_UNAVAILABLE")
	}
	r := rows[match]
	if !r.Published || !allowed(engine, r.Version) {
		return InstallSelection{}, selectionRefusal("RELEASE_UNAVAILABLE")
	}
	assets, err := hyAssets(r)
	if err != nil {
		return InstallSelection{}, err
	}
	if !ready(r, assets) {
		return InstallSelection{}, selectionRefusal("RELEASE_UNAVAILABLE")
	}
	for _, a := range assets {
		if a["arch"] != arch {
			continue
		}
		file, _ := a["file"].(string)
		url, _ := a["url"].(string)
		sha, _ := a["sha256"].(string)
		return installArtifact(engine, r.Version, textOr(r.Tag, r.Label), textOr(r.Repository, ""), arch, file, url, sha)
	}
	return InstallSelection{}, selectionRefusal("ARTIFACT_URL_REQUIRED")
}

func installArtifact(engine, version, tag, repo, arch, file, url, sha string) (InstallSelection, error) {
	if !fileRE.MatchString(file) || !digestRE.MatchString(sha) || url == "" ||
		!strings.HasSuffix(url, "/"+file) || nodecreate.ArtifactURL("", "", "", url) != url {
		return InstallSelection{}, selectionRefusal("ARTIFACT_URL_REQUIRED")
	}
	return InstallSelection{Engine: engine, Version: version, Tag: tag, Repository: repo, Arch: arch, File: file, URL: url, SHA256: sha}, nil
}

func containsArch(arch string) bool {
	for _, a := range arches {
		if a == arch {
			return true
		}
	}
	return false
}
