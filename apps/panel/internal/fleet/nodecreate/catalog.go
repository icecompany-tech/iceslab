package nodecreate

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/names"
)

//go:generate node --experimental-strip-types generate.mjs
//go:embed builtins.json
var builtinData []byte

type asset struct {
	File string `json:"file"`
	SHA  string `json:"sha256"`
	URL  string `json:"url,omitempty"`
}
type release struct {
	Version string           `json:"version"`
	Tag     string           `json:"tag"`
	Repo    string           `json:"repo,omitempty"`
	Assets  map[string]asset `json:"assets,omitempty"`
	Commit  string           `json:"commit,omitempty"`
	Catalog bool             `json:"catalog,omitempty"`
}
type builtin struct {
	Pinned   *string
	Ceiling  string
	KnownBad []struct{ From, Before string }
	Releases []release
}
type manifest map[string]builtin
type rowAsset struct {
	Arch, File, URL, Issue string
	SHA                    string `json:"sha256"`
	Verified               bool
}
type versionRow struct {
	CatalogID                                    string `json:"catalog_id"`
	Version, Origin, Visibility, Tag, Repository string
	Assets                                       []rowAsset
}
type hyRow struct {
	Label, Version, Origin string
	Tag                    *string
	Repository, Issue      string
	Manifest               []rowAsset
}
type catalog struct {
	HyLabel  *string
	Hy       *hyRow
	Entries  map[string]string
	Policies map[string]*string
	Versions []versionRow
}

var catalogUUID = regexp.MustCompile(`(?i)^(?:[a-f0-9]{8}-[a-f0-9]{4}-[1-8][a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}|00000000-0000-0000-0000-000000000000|ffffffff-ffff-ffff-ffff-ffffffffffff)$`)
var hysteriaVersion = regexp.MustCompile(`^2\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)
var numericVersion = regexp.MustCompile(`^v?([0-9]+(?:\.[0-9]+)*)(?:-([0-9A-Za-z.]+))?$`)
var managedVersion = regexp.MustCompile(`^[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}(?:-[a-zA-Z0-9.]+)?$`)
var repoName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]*/[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
var tagName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._+-]*(/[a-zA-Z0-9][a-zA-Z0-9._+-]*)*$`)
var fileName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._+-]{0,127}$`)
var digest = regexp.MustCompile(`^[a-f0-9]{64}$`)

func readManifest() (manifest, error) {
	var m manifest
	if e := json.Unmarshal(builtinData, &m); e != nil {
		return nil, errors.New("invalid compiled core catalogue")
	}
	return m, nil
}
func comparison(a, b string) (int, bool) {
	x, y := numericVersion.FindStringSubmatch(strings.TrimSpace(a)), numericVersion.FindStringSubmatch(strings.TrimSpace(b))
	if x == nil || y == nil {
		return 0, false
	}
	left, right := strings.Split(x[1], "."), strings.Split(y[1], ".")
	for i := 0; i < max(len(left), len(right)); i++ {
		var l, r float64
		if i < len(left) {
			l, _ = strconv.ParseFloat(left[i], 64)
		}
		if i < len(right) {
			r, _ = strconv.ParseFloat(right[i], 64)
		}
		if l < r {
			return -1, true
		}
		if l > r {
			return 1, true
		}
	}
	return 0, x[2] == y[2]
}
func (b builtin) allowed(v string) bool {
	if numericVersion.FindStringSubmatch(v) == nil {
		return false
	}
	for _, bad := range b.KnownBad {
		a, ok := comparison(v, bad.From)
		z, k := comparison(v, bad.Before)
		if (bad.From == "" || ok && a >= 0) && (bad.Before == "" || k && z < 0) {
			return false
		}
	}
	n, ok := comparison(v, b.Ceiling)
	return !ok || n <= 0
}
func (b builtin) find(v string) (release, bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	for _, r := range b.Releases {
		if r.Version == v {
			return r, true
		}
	}
	return release{}, false
}
func (b builtin) problem(c, v string) string {
	var list []string
	for _, r := range b.Releases {
		list = append(list, r.Version)
	}
	if len(list) == 0 {
		return c + ": nothing is listed to choose from"
	}
	return fmt.Sprintf("%s: %s is not a listed release (%s)", c, v, strings.Join(list, ", "))
}
func refused(problems ...string) *Refusal {
	return &Refusal{Code: "CORE_VERSION_NOT_LISTED", Message: "Core versions refused: " + strings.Join(problems, "; "), Problems: problems}
}
func unavailable(code string) *Refusal { return &Refusal{Code: code, Message: code} }
func component(adapter string) string {
	switch adapter {
	case "mtproto":
		return "mtg"
	case "mieru":
		return "mita"
	}
	return adapter
}
func adapters() []string { return []string{"xray", "singbox", "mieru", "mtproto"} }
func arches(a string) []string {
	if a == "mieru" {
		return []string{"amd64", "arm64"}
	}
	return []string{"amd64", "arm64", "armv7"}
}
func canonicalAsset(repo, tag, file, raw string) string {
	if raw != "" {
		if len(raw) > 2048 || strings.ContainsAny(raw, "\\ \t\r\n?#") {
			return ""
		}
		u, e := url.Parse(raw)
		if e != nil || !strings.EqualFold(u.Scheme, "https") || !strings.EqualFold(u.Host, "github.com") || u.User != nil {
			return ""
		}
		parts := strings.Split(strings.TrimPrefix(u.EscapedPath(), "/"), "/")
		if len(parts) < 6 || !strings.EqualFold(parts[2], "releases") || !strings.EqualFold(parts[3], "download") {
			return ""
		}
		repo = parts[0] + "/" + parts[1]
		tag, e = url.PathUnescape(strings.Join(parts[4:len(parts)-1], "/"))
		if e != nil {
			return ""
		}
		file, e = url.PathUnescape(parts[len(parts)-1])
		if e != nil {
			return ""
		}
	}
	if len(repo) > 165 || len(tag) > 255 || !repoName.MatchString(repo) || !tagName.MatchString(tag) || !fileName.MatchString(file) {
		return ""
	}
	tag = strings.NewReplacer("+", "%2B", "/", "%2F").Replace(tag)
	return "https://github.com/" + repo + "/releases/download/" + tag + "/" + file
}
func selection(adapter, pin string, b builtin) (id, version string) {
	if a, v, ok := strings.Cut(pin, "@"); ok {
		if !catalogUUID.MatchString(a) {
			return "", v
		}
		return a, v
	}
	if r, ok := b.find(pin); ok {
		return adapter, r.Version
	}
	return adapter, pin
}

type choice struct {
	r          release
	visibility string
}

func (c catalog) managed(id, adapter string, b builtin) (map[string]choice, bool) {
	rows := map[string]choice{}
	if id == adapter {
		for _, r := range b.Releases {
			if !managedVersion.MatchString(r.Version) || !b.allowed(r.Version) {
				continue
			}
			rows[r.Version] = choice{r, "always"}
		}
	} else {
		u, e := uuid.Parse(id)
		if e != nil || len(id) != 36 || c.Entries[u.String()] != adapter {
			return nil, false
		}
	}
	for _, row := range c.Versions {
		if row.CatalogID != id {
			continue
		}
		if r, ok := rows[row.Version]; ok {
			r.visibility = row.Visibility
			rows[row.Version] = r
			continue
		}
		r := release{Version: row.Version, Tag: row.Tag, Catalog: true, Assets: map[string]asset{}}
		if !managedVersion.MatchString(row.Version) || !b.allowed(row.Version) {
			continue
		}
		for _, a := range row.Assets {
			if !slices.Contains(arches(adapter), a.Arch) || !a.Verified || !digest.MatchString(a.SHA) || a.Issue == "UPSTREAM_CHANGED" {
				continue
			}
			repo := row.Repository
			if row.Origin == "custom" {
				repo = ""
			}
			addr := canonicalAsset(repo, row.Tag, a.File, a.URL)
			if addr != "" {
				r.Assets[a.Arch] = asset{File: a.File, SHA: a.SHA, URL: addr}
			}
		}
		rows[row.Version] = choice{r, row.Visibility}
	}
	return rows, true
}
func newer(v, other string) bool {
	if cmp, ok := comparison(v, other); ok {
		return cmp > 0
	}
	return names.Compare(v, other) > 0
}
func visible(r choice, rows map[string]choice, rec string) bool {
	if r.visibility == "hidden" || len(r.r.Assets) == 0 {
		return false
	}
	if r.visibility == "always" || r.r.Version == rec {
		return true
	}
	for arch := range r.r.Assets {
		latest := true
		for _, other := range rows {
			if _, ok := other.r.Assets[arch]; ok && other.visibility == "auto" && newer(other.r.Version, r.r.Version) {
				latest = false
				break
			}
		}
		if latest {
			return true
		}
	}
	return false
}
func (c catalog) hyRelease(b builtin) (release, error) {
	h := c.Hy
	if h == nil || !hysteriaVersion.MatchString(h.Version) || (numericVersion.MatchString(h.Version) && !b.allowed(h.Version)) {
		return release{}, unavailable("RELEASE_UNAVAILABLE")
	}
	tag := h.Label
	if h.Tag != nil {
		tag = *h.Tag
	}
	r := release{Version: h.Version, Tag: tag, Catalog: true, Assets: map[string]asset{}}
	for _, a := range h.Manifest {
		repo := ""
		if h.Origin == "github" && h.Tag != nil && *h.Tag != "" {
			repo = h.Repository
		}
		u := canonicalAsset(repo, tag, a.File, a.URL)
		if u == "" {
			return release{}, unavailable("ARTIFACT_URL_REQUIRED")
		}
		if !digest.MatchString(a.SHA) || !slices.Contains(arches("hysteria"), a.Arch) || !fileName.MatchString(a.File) {
			return release{}, unavailable("UNVERIFIED_ARTIFACT")
		}
		r.Assets[a.Arch] = asset{File: a.File, SHA: a.SHA, URL: u}
	}
	return r, nil
}

// resolve validates explicit choices before resolving policy defaults. Nothing is fetched.
func (c catalog) resolve(m manifest, pins map[string]string, engines func() ([]string, error), assigning bool, versionOrder ...string) (map[string]release, []string, error) {
	out := map[string]release{}
	for k, b := range m {
		if b.Pinned != nil {
			r, ok := b.find(*b.Pinned)
			if !ok {
				return nil, nil, errors.New("invalid compiled pin")
			}
			out[k] = r
		}
	}
	problems := map[string]string{}
	hy := m["hysteria"]
	if v, ok := pins["hysteria"]; ok && assigning {
		if _, listed := hy.find(v); !listed {
			r, e := c.hyRelease(hy)
			if e != nil || len(r.Assets) == 0 || c.Hy.Issue == "UPSTREAM_CHANGED" {
				problems["hysteria"] = hy.problem("hysteria", v)
			}
		}
	}
	for _, a := range adapters() {
		k := component(a)
		pin, ok := pins[k]
		if !ok || !assigning {
			continue
		}
		id, v := selection(a, pin, m[k])
		rows, known := c.managed(id, a, m[k])
		if !known {
			return nil, nil, refused(k + ": unknown catalogue")
		}
		r, found := rows[v]
		rec := ""
		if x, exists := c.Policies[id]; exists {
			if x != nil {
				rec = *x
			}
		} else if id == a && m[k].Pinned != nil {
			rec = *m[k].Pinned
		}
		if !found || !visible(r, rows, rec) {
			if _, listed := m[k].find(pin); !found && !listed {
				return nil, nil, refused(m[k].problem(k, pin))
			}
			return nil, nil, refused(k + ": release unavailable for this node")
		}
	}
	for _, k := range []string{"amneziawg-module", "amneziawg-tools", "caddy-naive"} {
		if v, ok := pins[k]; ok {
			r, ok := m[k].find(v)
			if !ok {
				problems[k] = m[k].problem(k, v)
			} else {
				out[k] = r
			}
		}
	}
	if len(problems) > 0 {
		// Parsed requests carry the original key order. Typed calls without it use a stable fallback.
		ordered := make([]string, 0, len(problems))
		for _, keys := range [][]string{versionOrder, {"hysteria", "amneziawg-module", "amneziawg-tools", "caddy-naive"}} {
			for _, k := range keys {
				if problem, ok := problems[k]; ok {
					ordered = append(ordered, problem)
					delete(problems, k)
				}
			}
		}
		return nil, nil, refused(ordered...)
	}
	selected, e := engines()
	if e != nil {
		return nil, nil, e
	}
	if c.HyLabel != nil && (slices.Contains(selected, "hysteria") || pins["hysteria"] != "") {
		v := *c.HyLabel
		if r, ok := hy.find(v); ok && r.Version == v {
			out["hysteria"] = r
		} else {
			r, e := c.hyRelease(hy)
			if e != nil {
				return nil, nil, e
			}
			out["hysteria"] = r
		}
	}
	for _, a := range adapters() {
		k := component(a)
		pin := pins[k]
		if pin == "" && !slices.Contains(selected, a) {
			continue
		}
		id, v := selection(a, pin, m[k])
		if id == "" {
			return nil, nil, unavailable("INVALID_CATALOG_SELECTION")
		}
		if v == "" {
			if rec := c.Policies[id]; rec != nil {
				v = *rec
			} else if p := m[k].Pinned; p != nil {
				v = *p
			}
		}
		rows, known := c.managed(id, a, m[k])
		if !known {
			return nil, nil, unavailable("CATALOG_NOT_FOUND")
		}
		r, ok := rows[v]
		if !ok || len(r.r.Assets) == 0 {
			return nil, nil, unavailable("RELEASE_UNAVAILABLE")
		}
		out[k] = r.r
	}
	return out, selected, nil
}
