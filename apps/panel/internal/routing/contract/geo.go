package contract

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/entries"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/names"
)

// GeoVersion is a verified version of a geo set. Tags are as stored: {name,
// entries, attrs?}, numbers as JSON numbers.
type GeoVersion struct {
	Version, Sha256, SourceSha256 string
	SizeBytes                     int32
	FetchedAt                     time.Time
	Tags                          []map[string]any
}

// TagNames are the names of the version's tags.
func (v GeoVersion) TagNames() []string {
	out := make([]string, 0, len(v.Tags))
	for _, t := range v.Tags {
		if s, ok := t["name"].(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// GeoSet is a geo set with its current version, nil while it has none.
type GeoSet struct {
	ID                           uuid.UUID
	Name, Kind, SourceType       string
	SourceTag, URL, Sha256Source *string
	RefreshHours                 *int32
	Filename                     *string
	Format, Status               string
	CheckedAt                    *time.Time
	Error                        *string
	CreatedAt, UpdatedAt         time.Time
	Current                      *GeoVersion
}

// GeoRef names a geo reference in a rule entry.
type GeoRef = entries.GeoRef

// ParseGeoRef reads a geo reference without consulting a database.
func ParseGeoRef(entry, field string) *GeoRef { return entries.ParseGeoRef(entry, field) }

// RoutePolicyGeoRefs are the geo references of a route policy's lists, in their
// order: the domain ones first, then the address ones (geoip:, ext-ip:), as
// splitPolicyEntries files them (geo-refs.ts:70-75).
func RoutePolicyGeoRefs(entries []string) []GeoRef {
	var domains, ips []GeoRef
	for _, raw := range entries {
		e := names.Trim(raw)
		switch {
		case strings.HasPrefix(e, "geoip:") || strings.HasPrefix(e, "ext-ip:"):
			if r := ParseGeoRef(e, "ip"); r != nil {
				ips = append(ips, *r)
			}
		case strings.HasPrefix(e, "geosite:") || strings.HasPrefix(e, "ext:") || strings.HasPrefix(e, "ext-domain:"):
			if r := ParseGeoRef(e, "domain"); r != nil {
				domains = append(domains, *r)
			}
		}
	}
	return append(domains, ips...)
}

// NodeFileName is the set's file on a node: a built-in under xray's own name, an
// operator's as iceslab-<name>.dat.
func NodeFileName(name, sourceType string) string {
	if sourceType == "builtin" {
		return name + ".dat"
	}
	return "iceslab-" + name + ".dat"
}

// XrayGeoEntry is xrayGeoEntry (geo-names.ts:33-44): an operator's set named as the
// file xray finds it in on the node, ext:<set>:<tag> as ext:iceslab-<set>.dat:<tag>.
func XrayGeoEntry(entry string) string {
	for _, prefix := range []string{"ext:", "ext-domain:", "ext-ip:"} {
		rest, ok := strings.CutPrefix(entry, prefix)
		if !ok {
			continue
		}
		cut := strings.Index(rest, ":")
		if cut <= 0 || strings.HasSuffix(rest[:cut], ".dat") {
			return entry
		}
		return prefix + "iceslab-" + rest[:cut] + ".dat" + rest[cut:]
	}
	return entry
}

// ChainRuleSetFileName is the chain's rule-set of one tag of one set.
func ChainRuleSetFileName(set, tag string) string {
	return "iceslab-" + set + "." + names.Lower(tag) + ".json"
}

// GeoFile is a file one version of a set puts on a node (geo-push.ts:121-160).
type GeoFile struct {
	Name, Sha256, Reader string
	Size                 int
	SetID                uuid.UUID
	SetName, SetVersion  string
	VersionSha           string
	ChainTag, ChainKind  string
}

// VersionRef is the part of a version a file is made from.
type VersionRef struct {
	Version, Sha256 string
	SizeBytes       int32
}

// GeoSets answers about the geo sets.
type GeoSets struct {
	store *geoStore
	*geoCache
}

type parsedFile struct {
	index *GeoIndex
	blob  []byte
}

type geoCache struct {
	parsed *contentCache[parsedFile]
	built  *contentCache[*builtRuleSet]
}

// Immutable results are keyed by content digest. Readers with a transaction
// never wait for another reader's database connection while holding a cache lock.
type contentCache[T any] struct {
	mu      sync.Mutex
	entries map[string]T
	order   []string
	limit   int
}

func newContentCache[T any](limit int) *contentCache[T] {
	return &contentCache[T]{entries: make(map[string]T), limit: limit}
}

func (c *contentCache[T]) get(key string) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	value, ok := c.entries[key]
	return value, ok
}

func (c *contentCache[T]) put(key string, value T) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[key]; ok {
		return
	}
	if len(c.order) == c.limit {
		delete(c.entries, c.order[0])
		c.order = c.order[1:]
	}
	c.order = append(c.order, key)
	c.entries[key] = value
}

type builtRuleSet struct {
	size   int
	sha256 string
}

// List gives the public geo catalog, by source type and name.
func (g *GeoSets) List(ctx context.Context) ([]GeoSet, error) { return g.store.sets(ctx, nil, nil) }

// ByNames includes the managed rule lists whose files the node's rules reference.
func (g *GeoSets) ByNames(ctx context.Context, names []string) ([]GeoSet, error) {
	if len(names) == 0 {
		return []GeoSet{}, nil
	}
	return g.store.sets(ctx, nil, names)
}

// Get gives one public geo set; a managed rule list has its own API.
func (g *GeoSets) Get(ctx context.Context, id uuid.UUID) (GeoSet, bool, error) {
	sets, err := g.store.sets(ctx, &id, nil)
	if err != nil || len(sets) == 0 {
		return GeoSet{}, false, err
	}
	return sets[0], true, nil
}

// Versions gives each asked version of a set, by id.
func (g *GeoSets) Versions(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]VersionRef, error) {
	return g.store.versions(ctx, ids)
}

// FilesOf are the files a version of a set puts on a node: its .dat, and for a
// geosite or geoip set one chain rule-set per tag the version has.
func (g *GeoSets) FilesOf(ctx context.Context, s GeoSet, v VersionRef, chainTags []string) ([]GeoFile, error) {
	base := GeoFile{SetID: s.ID, SetName: s.Name, SetVersion: v.Version, VersionSha: v.Sha256}
	dat := base
	dat.Name, dat.Sha256, dat.Size, dat.Reader = NodeFileName(s.Name, s.SourceType), v.Sha256, int(v.SizeBytes), "xray"
	files := []GeoFile{dat}
	if s.Kind != "geosite" && s.Kind != "geoip" {
		return files, nil
	}
	for _, tag := range chainTags {
		rs, err := g.ruleSet(ctx, v.Sha256, tag, s.Kind)
		if err != nil {
			return nil, err
		}
		if rs == nil {
			continue
		}
		f := base
		f.Name, f.Sha256, f.Size, f.Reader = ChainRuleSetFileName(s.Name, tag), rs.sha256, rs.size, "chain"
		f.ChainTag, f.ChainKind = tag, s.Kind
		files = append(files, f)
	}
	return files, nil
}

func (g *GeoSets) ruleSet(ctx context.Context, versionSha, tag, kind string) (*builtRuleSet, error) {
	key := kind + "|" + versionSha + "|" + tag
	if b, ok := g.built.get(key); ok {
		return b, nil
	}
	pk := kind + "|" + versionSha
	file, ok := g.parsed.get(pk)
	if !ok {
		blob, err := g.store.blob(ctx, versionSha)
		if err != nil {
			return nil, err
		}
		index, err := ParseGeoDat(blob, kind)
		if err != nil {
			return nil, fmt.Errorf("geo file %s: %w", versionSha, err)
		}
		file = parsedFile{index, blob}
		g.parsed.put(pk, file)
	}
	raw, found, err := file.index.RuleSet(file.blob, tag)
	if err != nil {
		return nil, fmt.Errorf("rule-set %s: %w", tag, err)
	}
	var out *builtRuleSet
	if found {
		sum := sha256.Sum256(raw)
		out = &builtRuleSet{size: len(raw), sha256: hex.EncodeToString(sum[:])}
	}
	g.built.put(key, out)
	return out, nil
}

func tagsOf(raw []byte) []map[string]any {
	var tags []map[string]any
	_ = json.Unmarshal(raw, &tags) // a value that is not a list of tags has none
	if tags == nil {
		tags = []map[string]any{}
	}
	return tags
}
