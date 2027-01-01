package corereleases

import (
	"encoding/json"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/corereleases/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodecreate"
	"regexp"
	"slices"
	"strings"
)

//nolint:gochecknoglobals // Read-only architecture order from the shared release contract.
var arches = []string{"amd64", "arm64", "armv7"}
var versionRE = regexp.MustCompile(`^[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}(?:-[0-9A-Za-z.]+)?$`)
var labelRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9.+_-]{0,63}$`)
var fileRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.+-]{0,127}$`)
var digestRE = regexp.MustCompile(`^[a-f0-9]{64}$`)
var repoRE = regexp.MustCompile(`(?i)^[a-z0-9][a-z0-9-]*/[a-z0-9][a-z0-9._-]*$`)
var homepageRE = regexp.MustCompile(`(?i)^https://github\.com/([^/?#]+/[^/?#]+)/?(?:[?#].*)?$`)

func repoSlug(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if len(s) > 2048 {
		return "", false
	}
	if m := homepageRE.FindStringSubmatch(s); m != nil {
		s = m[1]
		if strings.HasSuffix(strings.ToLower(s), ".git") {
			s = s[:len(s)-4]
		}
	}
	return s, len(s) <= 165 && repoRE.MatchString(s)
}
func allowed(engine, version string) bool {
	if engine == "hysteria" {
		if !strings.HasPrefix(version, "2.") {
			return false
		}
	} else if !versionRE.MatchString(version) {
		return false
	}
	m := static.Manifest[kind(engine)]
	for _, b := range m.KnownBad {
		x, a := nodecreate.CompareReleaseVersions(version, b.From)
		y, c := nodecreate.CompareReleaseVersions(version, b.Before)
		if (b.From == "" || a && x >= 0) && (b.Before == "" || c && y < 0) {
			return false
		}
	}
	n, ok := nodecreate.CompareReleaseVersions(version, m.Ceiling)
	return !ok || n <= 0
}
func hyAssets(r sqlcgen.HysteriaReleasesRow) ([]obj, error) {
	var stored []obj
	if e := json.Unmarshal(r.Manifest, &stored); e != nil || stored == nil {
		return nil, storedProblem("Hysteria manifest")
	}
	assets := []obj{}
	for _, v := range stored {
		arch, archOK := v["arch"].(string)
		file, fileOK := v["file"].(string)
		sha, has := v["sha256"]
		_, verify := v["verified"].(bool)
		hash, hashOK := sha.(string)
		if !archOK || !slices.Contains(arches, arch) || !fileOK || !fileRE.MatchString(file) || !has || (sha != nil && (!hashOK || !digestRE.MatchString(hash))) || !verify {
			return nil, storedProblem("Hysteria asset")
		}
		u, _ := v["url"].(string)
		if u != "" {
			u = nodecreate.ArtifactURL("", "", "", u)
		} else if r.Origin == "github" && r.Repository != nil && r.Tag != nil {
			u = nodecreate.ArtifactURL(*r.Repository, *r.Tag, file, "")
		}
		a := obj{"arch": arch, "file": file, "sha256": sha, "verified": u != "" && sha != nil}
		if u != "" {
			a["url"] = u
		}
		assets = append(assets, a)
	}
	return assets, nil
}
func ready(r sqlcgen.HysteriaReleasesRow, a []obj) bool {
	return len(a) > 0 && textOr(r.Issue, "") != "UPSTREAM_CHANGED" && !slices.ContainsFunc(a, func(v obj) bool { return v["verified"] != true })
}

// hysteriaLabelConflicts detects collisions between published database rows and
// built-in labels, which are outside the database's unique index.
func hysteriaLabelConflicts(rows []sqlcgen.HysteriaReleasesRow) map[string]bool {
	conflicts := make(map[string]bool)
	for _, builtin := range static.Manifest["hysteria"].Releases {
		if slices.ContainsFunc(rows, func(row sqlcgen.HysteriaReleasesRow) bool {
			return row.Published && row.Label == builtin.Version
		}) {
			conflicts[builtin.Version] = true
		}
	}
	return conflicts
}

func hyChoices(source sqlcgen.HysteriaSourcesRow, releases []sqlcgen.HysteriaReleasesRow) (obj, error) {
	conflicts := hysteriaLabelConflicts(releases)
	label := textOr(source.Recommended, static.Manifest["hysteria"].Pinned)
	selectable := !conflicts[label] && slices.ContainsFunc(static.Manifest["hysteria"].Releases, func(v release) bool { return v.Version == label })
	out := []obj{}
	for _, r := range releases {
		if !r.Published || conflicts[r.Label] || !allowed("hysteria", r.Version) {
			continue
		}
		a, e := hyAssets(r)
		if e != nil {
			return nil, e
		}
		if !ready(r, a) {
			continue
		}
		out = append(out, obj{"label": r.Label, "version": r.Version})
		selectable = selectable || label == r.Label
	}
	var rec any
	if selectable {
		rec = label
	}
	return obj{"recommended": rec, "releases": out}, nil
}
func hyCatalog(s sqlcgen.HysteriaSourcesRow, releases []sqlcgen.HysteriaReleasesRow) (obj, error) {
	conflicts := hysteriaLabelConflicts(releases)
	out := []obj{}
	for _, r := range releases {
		a, e := hyAssets(r)
		if e != nil {
			return nil, e
		}
		missing := slices.ContainsFunc(a, func(a obj) bool { return a["url"] == nil })
		v := obj{"id": r.ID.String(), "label": r.Label, "version": r.Version, "origin": r.Origin, "tag": r.Tag, "repository": r.Repository, "published": r.Published && !missing, "issue": r.Issue, "revision": r.Revision, "assets": a}
		if missing {
			v["issue"] = "ARTIFACT_URL_REQUIRED"
			if r.Published && r.Origin == "custom" {
				v["requiresRelink"] = true
			}
		}
		if r.Published && conflicts[r.Label] {
			v["published"] = false
			if r.Issue == nil && !missing {
				v["issue"] = "LABEL_EXISTS"
			}
		}
		out = append(out, v)
	}
	for _, r := range static.Manifest["hysteria"].Releases {
		assets := []obj{}
		for _, arch := range arches {
			a, ok := r.Assets[arch]
			if ok {
				assets = append(assets, obj{"arch": arch, "file": a.File, "sha256": a.Sha, "verified": true})
			}
		}
		v := obj{"id": "builtin-" + r.Version, "label": r.Version, "version": r.Version, "origin": "builtin", "tag": r.Tag, "repository": "apernet/hysteria", "published": !conflicts[r.Version], "issue": nil, "revision": 0, "assets": assets}
		if conflicts[r.Version] {
			v["issue"] = "LABEL_EXISTS"
		}
		out = append(out, v)
	}
	return obj{"settings": obj{"repository": s.Repository, "enabled": s.Enabled, "prereleases": s.Prereleases, "autoPublish": s.AutoPublish, "intervalHours": s.IntervalHours}, "checkedAt": stamp(s.CheckedAt), "lastError": s.LastError, "recommended": textOr(s.Recommended, static.Manifest["hysteria"].Pinned), "releases": out}, nil
}
