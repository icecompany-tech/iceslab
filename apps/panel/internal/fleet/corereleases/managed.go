package corereleases

import (
	"encoding/json"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/corereleases/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodecreate"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
	"slices"
	"time"
)

//nolint:gochecknoglobals // Read-only built-in repository identities from the shared manifest.
var primary = map[string]entry{
	"xray":    {ID: "xray", Name: "Xray", Adapter: "xray", Source: "github", Repository: new("XTLS/Xray-core")},
	"singbox": {ID: "singbox", Name: "sing-box", Adapter: "singbox", Source: "github", Repository: new(static.Manifest["singbox"].Releases[0].Repo)},
	"mieru":   {ID: "mieru", Name: "Mieru", Adapter: "mieru", Source: "github", Repository: new("enfein/mieru")},
	"mtproto": {ID: "mtproto", Name: "MTProto (mtg)", Adapter: "mtproto", Source: "github", Repository: new("9seconds/mtg")},
}

type mAsset struct {
	Arch     string  `json:"arch"`
	File     string  `json:"file"`
	URL      string  `json:"url,omitempty"`
	SHA      *string `json:"sha256"`
	Verified bool    `json:"verified"`
	Issue    *string `json:"issue"`
}
type mVersion struct {
	Version    string   `json:"version"`
	Tag        string   `json:"tag"`
	Repository *string  `json:"repository"`
	Origin     string   `json:"origin"`
	Visibility string   `json:"visibility"`
	Compatible bool     `json:"compatible"`
	Visible    []string `json:"visibleArches"`
	Assets     []mAsset `json:"assets"`
}
type mState struct {
	Policy   sqlcgen.ManagedPolicyRow
	Versions []mVersion
	Entry    entry
	PolicyPresent bool
}

func supported(id string) []string {
	if id == "mieru" {
		return arches[:2]
	}
	return arches
}
func defaults(e entry) sqlcgen.ManagedPolicyRow {
	p := sqlcgen.ManagedPolicyRow{Repository: e.Repository, IntervalHours: 6, Arches: supported(e.Adapter)}
	if managed(e.ID) {
		p.Recommended = new(static.Manifest[kind(e.Adapter)].Pinned)
	}
	return p
}
func visibility(s string) bool { return s == "auto" || s == "always" || s == "hidden" }
func managedState(e entry, p sqlcgen.ManagedPolicyRow, stored []sqlcgen.ManagedReleasesRow) (mState, error) {
	m := static.Manifest[kind(e.Adapter)]
	as := supported(e.Adapter)
	vm := map[string]mVersion{}
	if e.ID == e.Adapter {
		for _, r := range m.Releases {
			repo := r.Repo
			if repo == "" {
				repo = *primary[e.Adapter].Repository
			}
			v := mVersion{Version: r.Version, Tag: r.Tag, Repository: &repo, Origin: "builtin", Visibility: "always", Compatible: allowed(e.Adapter, r.Version), Assets: []mAsset{}, Visible: []string{}}
			for _, a := range as {
				if b, ok := r.Assets[a]; ok {
					v.Assets = append(v.Assets, mAsset{Arch: a, File: b.File, SHA: new(b.Sha), Verified: true})
				}
			}
			vm[v.Version] = v
		}
	}
	for _, r := range stored {
		if !visibility(r.Visibility) {
			return mState{}, invalid("visibility")
		}
		if old, ok := vm[r.Version]; ok {
			old.Visibility = r.Visibility
			vm[r.Version] = old
			continue
		}
		if !slices.Contains([]string{"builtin", "manual", "auto", "discovered", "custom"}, r.Origin) {
			return mState{}, invalid("origin")
		}
		var assets []mAsset
		if json.Unmarshal(r.Assets, &assets) != nil || assets == nil {
			return mState{}, storedProblem("managed assets")
		}
		v := mVersion{Version: r.Version, Tag: r.Tag, Repository: r.Repository, Origin: r.Origin, Visibility: r.Visibility, Compatible: allowed(e.Adapter, r.Version), Assets: []mAsset{}, Visible: []string{}}
		for _, a := range assets {
			if !slices.Contains(arches, a.Arch) || a.SHA != nil && !digestRE.MatchString(*a.SHA) {
				return mState{}, invalid("assets")
			}
			if !slices.Contains(as, a.Arch) {
				continue
			}
			src := a.URL
			u := ""
			if src != "" {
				u = nodecreate.ArtifactURL("", "", "", src)
			} else if r.Origin != "custom" && r.Repository != nil {
				u = nodecreate.ArtifactURL(*r.Repository, r.Tag, a.File, "")
			}
			a.URL = u
			if u == "" {
				issue := "ARTIFACT_URL_REQUIRED"
				if src != "" {
					issue = "ARTIFACT_URL_INVALID"
				}
				a.Verified = false
				a.Issue = &issue
			} else {
				a.Verified = a.Verified && a.SHA != nil && textOr(a.Issue, "") != "UPSTREAM_CHANGED"
			}
			v.Assets = append(v.Assets, a)
		}
		vm[r.Version] = v
	}
	list := make([]mVersion, 0, len(vm))
	for _, v := range vm {
		list = append(list, v)
	}
	coll := collate.New(language.English)
	slices.SortFunc(list, func(a, b mVersion) int {
		if n, ok := nodecreate.CompareReleaseVersions(b.Version, a.Version); ok {
			return n
		}
		return coll.CompareString(b.Version, a.Version)
	})
	for _, a := range as {
		first := true
		for i := range list {
			r := &list[i]
			if !r.Compatible || r.Visibility == "hidden" || !slices.ContainsFunc(r.Assets, func(v mAsset) bool { return v.Arch == a && v.Verified }) {
				continue
			}
			newest := first && r.Visibility == "auto"
			if newest {
				first = false
			}
			if newest || r.Visibility == "always" || p.Recommended != nil && *p.Recommended == r.Version {
				r.Visible = append(r.Visible, a)
			}
		}
	}
	return mState{Policy: p, Versions: list, Entry: e}, nil
}
func (s mState) dto() (obj, error) {
	p := s.Policy
	run, e := projectRun(p.LastRun)
	if e != nil {
		return nil, e
	}
	as := []string{}
	for _, a := range p.Arches {
		if !slices.Contains(arches, a) {
			return nil, invalid("arches")
		}
		if slices.Contains(supported(s.Entry.Adapter), a) {
			as = append(as, a)
		}
	}
	var check any
	if p.Enabled && p.CheckedAt != nil {
		d := p.CheckedAt.Add(time.Duration(p.IntervalHours) * time.Hour)
		check = stamp(&d)
	}
	var ceil *string
	if c := static.Manifest[kind(s.Entry.Adapter)].Ceiling; c != "" {
		ceil = &c
	}
	return obj{"settings": obj{"repository": p.Repository, "enabled": p.Enabled, "prereleases": p.Prereleases, "intervalHours": p.IntervalHours, "arches": as}, "versionCeiling": ceil, "recommended": p.Recommended, "checkedAt": stamp(p.CheckedAt), "lastRun": run, "nextCheckAt": check, "lastError": p.LastError, "releases": s.Versions}, nil
}

type pick struct {
	Label   string   `json:"label"`
	Version string   `json:"version"`
	Arches  []string `json:"arches"`
}

func (s mState) picks(arch string) []pick {
	out := []pick{}
	for _, r := range s.Versions {
		if len(r.Visible) > 0 && (arch == "" || slices.Contains(r.Visible, arch)) {
			label := r.Version
			if !managed(s.Entry.ID) {
				label = s.Entry.ID + "@" + label
			}
			out = append(out, pick{label, r.Version, r.Visible})
		}
	}
	return out
}
func selection(r []pick, p *string, label bool) obj {
	var rec any
	if p != nil && slices.ContainsFunc(r, func(x pick) bool {
		if label {
			return x.Label == *p
		}
		return x.Version == *p
	}) {
		rec = *p
	}
	return obj{"recommended": rec, "releases": r}
}
