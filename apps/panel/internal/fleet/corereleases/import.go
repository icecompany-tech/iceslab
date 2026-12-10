package corereleases

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/corereleases/sqlcgen"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodecreate"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

type source struct {
	adapter, repo string
	pre           bool
}
type releaseRow struct {
	ID         int64  `json:"id"`
	Tag        string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name   string  `json:"name"`
		Digest *string `json:"digest"`
	} `json:"assets"`
}

func (s source) url() string { return "https://api.github.com/repos/" + s.repo + "/releases" }
func (s source) version(tag string) string {
	if s.adapter == "singbox" {
		tag = strings.TrimPrefix(tag, "core-singbox-v")
	}
	if (s.adapter == "mieru" || s.adapter == "mtproto") && !strings.HasPrefix(tag, "v") {
		return ""
	}
	return strings.TrimPrefix(tag, "v")
}
func names(engine, version, arch string) []string {
	switch engine {
	case "mieru":
		return []string{"mita_" + version + "_" + arch + ".deb"}
	case "mtproto":
		return []string{"mtg-" + version + "-linux-" + arch + ".tar.gz"}
	case "xray":
		return []string{static.Manifest["xray"].Releases[0].Assets[arch].File}
	}
	return []string{"sing-box-" + version + "-iceslab-linux-" + arch + ".tar.gz", "sing-box-" + version + "-linux-" + arch + ".tar.gz"}
}
func (s source) files(row releaseRow, prefer string) []mAsset {
	v := s.version(row.Tag)
	out := []mAsset{}
	for _, arch := range supported(s.adapter) {
		ns := names(s.adapter, v, arch)
		if prefer != "" && slices.Contains(ns, prefer) {
			ns = []string{prefer}
		}
		for _, n := range ns {
			i := slices.IndexFunc(row.Assets, func(a struct {
				Name   string  `json:"name"`
				Digest *string `json:"digest"`
			}) bool {
				return a.Name == n
			})
			if i < 0 {
				continue
			}
			a := row.Assets[i]
			u := nodecreate.ArtifactURL(s.repo, row.Tag, n, "")
			if u == "" {
				continue
			}
			var sum *string
			if a.Digest != nil {
				d := strings.TrimPrefix(*a.Digest, "sha256:")
				if digestRE.MatchString(d) {
					sum = &d
				}
			}
			out = append(out, mAsset{Arch: arch, File: n, URL: u, SHA: sum})
			break
		}
	}
	return out
}
func (s *Store) resolveSource(ctx context.Context, id string) (source, error) {
	q := sqlcgen.New(s.db)
	v, e := lookup(ctx, q, id)
	if e != nil {
		return source{}, e
	}
	p, e := q.ManagedPolicy(ctx, id)
	if e != nil && !missing(e) {
		return source{}, errors.New("read import policy failed")
	}
	repo := textOr(p.Repository, textOr(v.Repository, ""))
	if v.Source != "github" || repo == "" {
		return source{}, deny(409, "NO_GITHUB_SOURCE")
	}
	if !repoRE.MatchString(repo) || len(repo) > 165 {
		return source{}, deny(400, "INVALID_RELEASE_SOURCE")
	}
	return source{v.Adapter, repo, p.Prereleases}, nil
}
func (s *Store) batch(ctx context.Context, url string, limit int) ([]releaseRow, error) {
	b, e := s.fetch(ctx, url, limit, "")
	if e != nil {
		return nil, e
	}
	var rows []releaseRow
	if json.Unmarshal(b, &rows) != nil || rows == nil {
		return nil, invalid("")
	}
	return rows, nil
}
func (s *Store) items(ctx context.Context, src source) ([]releaseRow, error) {
	rows := []releaseRow{}
	for p := 1; p <= 20; p++ {
		batch, e := s.batch(ctx, src.url()+"?per_page=100&page="+strconv.Itoa(p), 12<<20)
		if e != nil {
			return nil, e
		}
		for _, r := range batch {
			if !r.Draft && (!r.Prerelease || src.pre) && validateVersion(src.version(r.Tag)) && len(src.files(r, "")) > 0 {
				rows = append(rows, r)
			}
		}
		if len(batch) < 100 {
			return rows, nil
		}
	}
	return nil, deny(502, "SOURCE_LIST_TOO_LARGE")
}
func (s *Store) Upstream(ctx context.Context, id string) (obj, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	src, e := s.resolveSource(ctx, id)
	if e != nil {
		return nil, e
	}
	rs, e := s.items(ctx, src)
	if e != nil {
		return nil, e
	}
	out := []obj{}
	for _, r := range rs {
		v := src.version(r.Tag)
		if !allowed(src.adapter, v) {
			continue
		}
		a := []obj{}
		for _, f := range src.files(r, "") {
			a = append(a, obj{"arch": f.Arch, "file": f.File})
		}
		out = append(out, obj{"version": v, "tag": r.Tag, "prerelease": r.Prerelease, "assets": a})
	}
	return obj{"releases": out}, nil
}

type target struct{ tag, arch, file string }

func releaseTarget(raw string, src source) (target, error) {
	u, e := url.Parse(raw)
	if e != nil || u.User != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") {
		return target{}, deny(400, "RELEASE_LINK_INVALID")
	}
	p := strings.Split(strings.Trim(strings.TrimSuffix(u.EscapedPath(), "/"), "/"), "/")
	if len(p) < 2 {
		return target{}, deny(400, "RELEASE_LINK_INVALID")
	}
	if !strings.EqualFold(strings.Join(p[:2], "/"), src.repo) {
		return target{}, deny(400, "RELEASE_REPOSITORY_MISMATCH")
	}
	path := strings.Join(p[2:], "/")
	if path == "" || path == "releases" || path == "releases/latest" {
		return target{}, nil
	}
	if len(p) >= 5 && p[2] == "releases" && validateVersion(src.version(p[4])) {
		if len(p) == 5 && p[3] == "tag" {
			return target{tag: p[4]}, nil
		}
		if len(p) == 6 && p[3] == "download" {
			for _, arch := range supported(src.adapter) {
				if slices.Contains(names(src.adapter, src.version(p[4]), arch), p[5]) {
					return target{p[4], arch, p[5]}, nil
				}
			}
		}
	}
	return target{}, deny(400, "RELEASE_LINK_INVALID")
}
func (s *Store) release(ctx context.Context, src source, tag string) (releaseRow, error) {
	path := "/latest"
	if tag != "" {
		if !validateVersion(src.version(tag)) {
			return releaseRow{}, deny(400, "RELEASE_LINK_INVALID")
		}
		path = "/tags/" + url.PathEscape(tag)
	}
	b, e := s.fetch(ctx, src.url()+path, 12<<20, "RELEASE_NOT_FOUND")
	if e != nil {
		return releaseRow{}, e
	}
	var r releaseRow
	if json.Unmarshal(b, &r) != nil || r.Assets == nil {
		return r, invalid("")
	}
	if tag == "" && src.adapter != "xray" && (!validateVersion(src.version(r.Tag)) || len(src.files(r, "")) == 0) {
		src.pre = false
		list, e := s.items(ctx, src)
		if e != nil {
			return r, e
		}
		sort.SliceStable(list, func(i, j int) bool {
			n, _ := nodecreate.CompareReleaseVersions(src.version(list[i].Tag), src.version(list[j].Tag))
			return n > 0
		})
		for _, v := range list {
			if allowed(src.adapter, src.version(v.Tag)) {
				return v, nil
			}
		}
		return r, deny(404, "RELEASE_NOT_FOUND")
	}
	if !validateVersion(src.version(r.Tag)) || tag != "" && tag != r.Tag || r.Draft || r.Prerelease && (tag == "" || !src.pre) {
		return r, deny(409, "RELEASE_UNAVAILABLE")
	}
	return r, nil
}

type importResult struct {
	Version string   `json:"version"`
	Assets  []mAsset `json:"assets"`
}

func (s *Store) register(ctx context.Context, id string, src source, r releaseRow, req []string, origin, vis, lease, prefer string) (importResult, error) {
	v := src.version(r.Tag)
	if !allowed(src.adapter, v) {
		return importResult{}, deny(409, "VERSION_BLOCKED")
	}
	available := src.files(r, prefer)
	res := importResult{Version: v, Assets: []mAsset{}}
	e := s.write(ctx, func(q *sqlcgen.Queries) error {
		en, e := lookup(ctx, q, id)
		if e != nil {
			return e
		}
		if e = lockManaged(ctx, q, en); e != nil {
			return e
		}
		st, e := stateOf(ctx, q, en)
		if e != nil {
			return e
		}
		if !strings.EqualFold(textOr(st.Policy.Repository, ""), src.repo) {
			return deny(409, "SOURCE_CHANGED")
		}
		if lease != "" {
			l, e := q.ManagedLeaseInfo(ctx, id)
			if e != nil || l.ScanID == nil || *l.ScanID != lease {
				return deny(409, "SOURCE_CHANGED")
			}
		}
		if vis == "hidden" && textOr(st.Policy.Recommended, "") == v {
			return deny(409, "DEFAULT_CANNOT_BE_HIDDEN")
		}
		var current *mVersion
		for i := range st.Versions {
			if st.Versions[i].Version == v {
				current = &st.Versions[i]
				break
			}
		}
		filter := func(list []mAsset) {
			for _, a := range list {
				if slices.Contains(req, a.Arch) {
					res.Assets = append(res.Assets, a)
				}
			}
		}
		if current != nil {
			if current.Origin == "custom" || !strings.EqualFold(textOr(current.Repository, ""), src.repo) {
				return deny(409, "VERSION_EXISTS")
			}
			if current.Origin == "builtin" {
				if vis != "" && vis != current.Visibility {
					if e = q.SetManagedVisibility(ctx, sqlcgen.SetManagedVisibilityParams{CatalogID: id, Version: v, Origin: "builtin", Tag: current.Tag, Repository: current.Repository, Visibility: vis}); e != nil {
						return errors.New("write builtin visibility failed")
					}
				}
				filter(current.Assets)
				return nil
			}
		}
		assets := slices.Clone(available)
		if current != nil {
			assets = slices.Clone(current.Assets)
			if current.Origin != "discovered" {
				origin = current.Origin
			}
			if vis == "" {
				vis = current.Visibility
			}
		}
		if vis == "" {
			vis = "auto"
		}
		for _, arch := range req {
			i := slices.IndexFunc(assets, func(a mAsset) bool { return a.Arch == arch })
			j := slices.IndexFunc(available, func(a mAsset) bool { return a.Arch == arch })
			var next mAsset
			if i >= 0 && assets[i].SHA != nil && (assets[i].Verified || textOr(assets[i].Issue, "") == "UPSTREAM_CHANGED") && (j < 0 || textOr(assets[i].SHA, "") != textOr(available[j].SHA, "")) {
				next = assets[i]
				next.Verified = false
				next.Issue = new("UPSTREAM_CHANGED")
			} else if j >= 0 {
				next = available[j]
				next.Verified = next.SHA != nil
				if !next.Verified {
					next.Issue = new("MISSING_CHECKSUM")
				}
			} else {
				next = mAsset{Arch: arch, File: names(src.adapter, v, arch)[0], Issue: new("NO_FILES")}
			}
			if i < 0 {
				assets = append(assets, next)
			} else {
				assets[i] = next
			}
		}
		b, e := json.Marshal(assets)
		if e != nil {
			return errors.New("encode imported release failed")
		}
		e = q.RegisterManaged(ctx, sqlcgen.RegisterManagedParams{CatalogID: id, Version: v, Tag: r.Tag, Repository: &src.repo, Assets: b, Origin: origin, Visibility: vis})
		if e != nil {
			return errors.New("write imported release failed")
		}
		filter(assets)
		return nil
	})
	if e != nil {
		return importResult{}, e
	}
	return res, nil
}
func inputArches(v any) ([]string, bool) {
	a, ok := v.([]any)
	if !ok || len(a) == 0 || len(a) > len(arches) {
		return nil, false
	}
	o := []string{}
	for _, x := range a {
		k, _ := x.(string)
		if !supportedArch(k) || slices.Contains(o, k) {
			return nil, false
		}
		o = append(o, k)
	}
	return o, true
}
func (s *Store) Download(ctx context.Context, id string, input any) (obj, error) {
	f := parseFields(input)
	tag, tagged := f.m["tag"].(string)
	link, linked := f.m["releaseUrl"].(string)
	if tagged == linked || tagged && (tag == "" || len(tag) > 80) || linked && (len(strings.TrimSpace(link)) == 0 || len(link) > 2048) {
		return nil, invalid("")
	}
	vis, ok := f.m["visibility"].(string)
	if !ok && linked && f.m["visibility"] == nil {
		vis = "always"
	}
	if !visibility(vis) {
		return nil, invalid("visibility")
	}
	var req []string
	if a, has := f.m["arches"]; has {
		req, ok = inputArches(a)
		if !ok {
			return nil, invalid("arches")
		}
	} else if tagged {
		return nil, invalid("arches")
	}
	src, e := s.resolveSource(ctx, id)
	if e != nil {
		return nil, e
	}
	t := target{tag: tag}
	if linked {
		t, e = releaseTarget(strings.TrimSpace(link), src)
		if e != nil {
			return nil, e
		}
	}
	for _, k := range req {
		if !slices.Contains(supported(src.adapter), k) {
			return nil, deny(400, "INVALID_ARCH")
		}
	}
	if t.arch != "" && req != nil && (len(req) != 1 || req[0] != t.arch) {
		return nil, deny(400, "INVALID_ARCH")
	}
	ctx, stop := context.WithTimeout(ctx, 4*time.Minute)
	defer stop()
	r, e := s.release(ctx, src, t.tag)
	if e != nil {
		return nil, e
	}
	available := src.files(r, t.file)
	if t.arch != "" {
		if !slices.ContainsFunc(available, func(a mAsset) bool { return a.Arch == t.arch }) {
			return nil, deny(409, "NO_FILES")
		}
		req = []string{t.arch}
	} else if req == nil {
		for _, a := range available {
			req = append(req, a.Arch)
		}
	}
	if len(req) == 0 {
		return nil, deny(409, "NO_FILES")
	}
	out, e := s.register(ctx, id, src, r, req, "manual", vis, "", t.file)
	if e != nil {
		return nil, e
	}
	result, e := s.Managed(ctx, id, "", false, false)
	if e != nil {
		return nil, e
	}
	result["importResult"] = out
	return result, nil
}
