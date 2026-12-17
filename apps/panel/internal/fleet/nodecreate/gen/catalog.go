// Package gen owns the build-time projection of the shared core catalogue.
// It deliberately has no dependency on the nodecreate runtime package.
package gen

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

func componentOrder() []string {
	return []string{
		"xray", "singbox", "hysteria", "amneziawg-module",
		"amneziawg-tools", "mtg", "mita", "caddy-naive",
	}
}

type sourceAsset struct {
	URL    string `json:"url,omitempty"`
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
}

type sourceRelease struct {
	Catalog   bool                   `json:"catalog,omitempty"`
	Version   string                 `json:"version"`
	Tag       string                 `json:"tag"`
	Repo      string                 `json:"repo,omitempty"`
	Assets    map[string]sourceAsset `json:"assets,omitempty"`
	Commit    string                 `json:"commit,omitempty"`
	Why       string                 `json:"why"`
	CheckedAt string                 `json:"checkedAt"`
}

type sourceCeiling struct {
	Max    string `json:"max"`
	Reason string `json:"reason"`
}

type sourceKnownBad struct {
	From   string `json:"from,omitempty"`
	Before string `json:"before,omitempty"`
	Reason string `json:"reason"`
}

type sourceEntry struct {
	ReportedBy     sourceReportedBy `json:"reportedBy"`
	Pinned         *string          `json:"pinned"`
	UnpinnedReason string           `json:"unpinnedReason,omitempty"`
	Releases       []sourceRelease  `json:"releases"`
	Ceiling        *sourceCeiling   `json:"ceiling"`
	KnownBad       []sourceKnownBad `json:"knownBad"`
}

type sourceReportedBy struct {
	Engine string `json:"engine"`
	Field  string `json:"field"`
}

type orderedCatalog struct {
	Keys   []string
	Values map[string]sourceEntry
}

func decodeCatalog(data []byte) (orderedCatalog, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return orderedCatalog{}, fmt.Errorf("read catalogue: %w", err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return orderedCatalog{}, errors.New("catalogue must be an object")
	}
	components := componentOrder()
	out := orderedCatalog{Values: make(map[string]sourceEntry, len(components))}
	for dec.More() {
		keyToken, err := dec.Token()
		if err != nil {
			return orderedCatalog{}, fmt.Errorf("read catalogue key: %w", err)
		}
		key, ok := keyToken.(string)
		if !ok || key == "" {
			return orderedCatalog{}, errors.New("catalogue key must be a string")
		}
		if _, exists := out.Values[key]; exists {
			return orderedCatalog{}, fmt.Errorf("duplicate catalogue key %q", key)
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return orderedCatalog{}, fmt.Errorf("read catalogue entry %q: %w", key, err)
		}
		entryDecoder := json.NewDecoder(bytes.NewReader(raw))
		entryDecoder.DisallowUnknownFields()
		var entry sourceEntry
		if err := entryDecoder.Decode(&entry); err != nil {
			return orderedCatalog{}, fmt.Errorf("decode catalogue entry %q: %w", key, err)
		}
		if err := ensureEOF(entryDecoder); err != nil {
			return orderedCatalog{}, fmt.Errorf("decode catalogue entry %q: %w", key, err)
		}
		if err := validateEntry(key, raw, entry); err != nil {
			return orderedCatalog{}, err
		}
		out.Keys = append(out.Keys, key)
		out.Values[key] = entry
	}
	if _, err := dec.Token(); err != nil {
		return orderedCatalog{}, fmt.Errorf("close catalogue: %w", err)
	}
	if err := ensureEOF(dec); err != nil {
		return orderedCatalog{}, fmt.Errorf("trailing catalogue data: %w", err)
	}
	if len(out.Keys) != len(components) {
		return orderedCatalog{}, fmt.Errorf("catalogue has %d components, want %d", len(out.Keys), len(components))
	}
	for i, component := range components {
		if out.Keys[i] != component {
			return orderedCatalog{}, fmt.Errorf("component order at %d is %q, want %q", i, out.Keys[i], component)
		}
	}
	for _, component := range components {
		if _, ok := out.Values[component]; !ok {
			return orderedCatalog{}, fmt.Errorf("missing component %q", component)
		}
	}
	return out, nil
}

func validateEntry(component string, raw json.RawMessage, entry sourceEntry) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return fmt.Errorf("validate catalogue entry %q: %w", component, err)
	}
	for _, field := range []string{"reportedBy", "pinned", "releases", "knownBad"} {
		if _, ok := fields[field]; !ok {
			return fmt.Errorf("catalogue entry %q is missing %s", component, field)
		}
	}
	for _, field := range []string{"reportedBy", "releases", "knownBad"} {
		if bytes.Equal(bytes.TrimSpace(fields[field]), []byte("null")) {
			return fmt.Errorf("catalogue entry %q has null %s", component, field)
		}
	}
	if entry.ReportedBy.Engine == "" || entry.ReportedBy.Field == "" {
		return fmt.Errorf("catalogue entry %q has an incomplete reportedBy", component)
	}
	wantEngine, wantField, ok := expectedReporter(component)
	if !ok || entry.ReportedBy.Engine != wantEngine || entry.ReportedBy.Field != wantField {
		return fmt.Errorf("catalogue entry %q has reportedBy %s.%s, want %s.%s", component, entry.ReportedBy.Engine, entry.ReportedBy.Field, wantEngine, wantField)
	}
	if entry.Pinned != nil && strings.TrimSpace(*entry.Pinned) == "" {
		return fmt.Errorf("catalogue entry %q has an empty pinned version", component)
	}
	if entry.Ceiling != nil && (strings.TrimSpace(entry.Ceiling.Max) == "" || strings.TrimSpace(entry.Ceiling.Reason) == "") {
		return fmt.Errorf("catalogue entry %q has an incomplete ceiling", component)
	}
	if entry.Pinned == nil && strings.TrimSpace(entry.UnpinnedReason) == "" && len(entry.Releases) == 0 {
		return fmt.Errorf("catalogue entry %q is unpinned without a reason", component)
	}
	if entry.Pinned != nil {
		found := false
		for _, release := range entry.Releases {
			if release.Version == *entry.Pinned {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("catalogue entry %q pins an unlisted version %q", component, *entry.Pinned)
		}
	}
	for index, release := range entry.Releases {
		if strings.TrimSpace(release.Version) == "" || strings.TrimSpace(release.Tag) == "" || strings.TrimSpace(release.Why) == "" || strings.TrimSpace(release.CheckedAt) == "" {
			return fmt.Errorf("catalogue entry %q release %d has an empty required field", component, index)
		}
		if release.Commit != "" {
			if len(release.Assets) != 0 || !isLowerHex(release.Commit, 40) {
				return fmt.Errorf("catalogue entry %q release %d has invalid commit source", component, index)
			}
		} else {
			if len(release.Assets) == 0 {
				return fmt.Errorf("catalogue entry %q release %d has neither assets nor commit", component, index)
			}
			for arch, asset := range release.Assets {
				if strings.TrimSpace(arch) == "" || strings.TrimSpace(asset.File) == "" || !isLowerHex(asset.SHA256, 64) {
					return fmt.Errorf("catalogue entry %q release %d has invalid %s asset", component, index, arch)
				}
			}
		}
	}
	return nil
}

func expectedReporter(component string) (string, string, bool) {
	switch component {
	case "xray":
		return "xray", "version", true
	case "singbox":
		return "singbox", "version", true
	case "hysteria":
		return "hysteria", "version", true
	case "amneziawg-module":
		return "amneziawg", "version", true
	case "amneziawg-tools":
		return "amneziawg", "toolsVersion", true
	case "mtg":
		return "mtproto", "version", true
	case "mita":
		return "mieru", "version", true
	case "caddy-naive":
		return "naive", "version", true
	default:
		return "", "", false
	}
}

func isLowerHex(value string, length int) bool {
	if len(value) != length {
		return false
	}
	for _, char := range value {
		if !(char >= '0' && char <= '9') && !(char >= 'a' && char <= 'f') {
			return false
		}
	}
	return true
}

func ensureEOF(dec *json.Decoder) error {
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("unexpected trailing value")
		}
		return err
	}
	return nil
}

type builtinAsset struct {
	URL    string `json:"url,omitempty"`
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
}

type builtinRelease struct {
	Version string                  `json:"version"`
	Tag     string                  `json:"tag"`
	Repo    string                  `json:"repo,omitempty"`
	Assets  map[string]builtinAsset `json:"assets,omitempty"`
	Commit  string                  `json:"commit,omitempty"`
}

type builtinKnownBad struct {
	From   string `json:"from,omitempty"`
	Before string `json:"before,omitempty"`
}

type builtinEntry struct {
	Pinned   *string           `json:"pinned"`
	Ceiling  *string           `json:"ceiling"`
	KnownBad []builtinKnownBad `json:"knownBad"`
	Releases []builtinRelease  `json:"releases"`
}

func project(entry sourceEntry) builtinEntry {
	result := builtinEntry{
		Pinned:   entry.Pinned,
		KnownBad: make([]builtinKnownBad, 0, len(entry.KnownBad)),
		Releases: make([]builtinRelease, 0, len(entry.Releases)),
	}
	if entry.Ceiling != nil {
		result.Ceiling = &entry.Ceiling.Max
	}
	for _, bad := range entry.KnownBad {
		result.KnownBad = append(result.KnownBad, builtinKnownBad{From: bad.From, Before: bad.Before})
	}
	for _, release := range entry.Releases {
		var assets map[string]builtinAsset
		if len(release.Assets) > 0 {
			assets = make(map[string]builtinAsset, len(release.Assets))
			for arch, asset := range release.Assets {
				assets[arch] = builtinAsset{URL: asset.URL, File: asset.File, SHA256: asset.SHA256}
			}
		}
		result.Releases = append(result.Releases, builtinRelease{
			Version: release.Version, Tag: release.Tag, Repo: release.Repo,
			Assets: assets, Commit: release.Commit,
		})
	}
	return result
}

// Render projects the shared JSON source into the compact runtime manifest.
func Render(data []byte) ([]byte, error) {
	catalog, err := decodeCatalog(data)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.WriteString("{\n")
	for i, key := range catalog.Keys {
		encodedKey, err := json.Marshal(key)
		if err != nil {
			return nil, fmt.Errorf("encode catalogue key %q: %w", key, err)
		}
		encodedEntry, err := json.MarshalIndent(project(catalog.Values[key]), "", "  ")
		if err != nil {
			return nil, fmt.Errorf("encode catalogue entry %q: %w", key, err)
		}
		lines := bytes.Split(encodedEntry, []byte{'\n'})
		if i > 0 {
			out.WriteString(",\n")
		}
		out.WriteString("  ")
		out.Write(encodedKey)
		out.WriteString(": ")
		out.Write(lines[0])
		for _, line := range lines[1:] {
			out.WriteString("\n  ")
			out.Write(line)
		}
	}
	out.WriteString("\n}\n")
	return out.Bytes(), nil
}

// Generate reads sourcePath and writes the deterministic runtime manifest.
func Generate(sourcePath, outputPath string) error {
	data, err := os.ReadFile(sourcePath)
	if err != nil {
		return fmt.Errorf("read source catalogue: %w", err)
	}
	rendered, err := Render(data)
	if err != nil {
		return fmt.Errorf("render source catalogue: %w", err)
	}
	if err := os.WriteFile(outputPath, rendered, 0o644); err != nil {
		return fmt.Errorf("write runtime catalogue: %w", err)
	}
	return nil
}

type gateRelease struct {
	Version string            `json:"version"`
	Tag     string            `json:"tag"`
	Commit  string            `json:"commit,omitempty"`
	Hashes  map[string]string `json:"hashes"`
}

type gateComponent struct {
	Name     string           `json:"name"`
	Engine   string           `json:"engine"`
	Field    string           `json:"field"`
	Pinned   *string          `json:"pinned"`
	Pair     []string         `json:"pair"`
	KnownBad []sourceKnownBad `json:"knownBad"`
	Ceiling  *sourceCeiling   `json:"ceiling,omitempty"`
	Releases []gateRelease    `json:"releases"`
}

type gateScript struct {
	Engine string
	Script string
}

func gateScripts() []gateScript {
	return []gateScript{
		{Engine: "xray", Script: "bootstrap-xray.sh"},
		{Engine: "singbox", Script: "bootstrap-singbox.sh"},
		{Engine: "hysteria", Script: "bootstrap-hysteria.sh"},
		{Engine: "amneziawg", Script: "bootstrap-amneziawg.sh"},
		{Engine: "mtproto", Script: "bootstrap-mtg.sh"},
		{Engine: "mieru", Script: "bootstrap-mieru.sh"},
		{Engine: "naive", Script: "bootstrap-naive.sh"},
	}
}

func envPrefix(component string) string {
	switch component {
	case "xray":
		return "XRAY"
	case "singbox":
		return "SINGBOX"
	case "hysteria":
		return "HYSTERIA"
	case "amneziawg-module":
		return "AWG_MODULE"
	case "amneziawg-tools":
		return "AWG_TOOLS"
	case "mtg":
		return "MTG"
	case "mita":
		return "MIERU"
	case "caddy-naive":
		return "CADDY_NAIVE"
	default:
		return ""
	}
}

func gatePair(component string, entry sourceEntry) []string {
	if len(entry.Releases) == 0 {
		return nil
	}
	prefix := envPrefix(component)
	if prefix == "" {
		return nil
	}
	if entry.Releases[0].Commit != "" {
		return []string{prefix + "_TAG", prefix + "_SHA"}
	}
	return []string{prefix + "_VERSION", prefix + "_SHA256"}
}

func gateComponentOf(name string, entry sourceEntry) gateComponent {
	result := gateComponent{
		Name: name, Engine: entry.ReportedBy.Engine, Field: entry.ReportedBy.Field,
		Pinned: entry.Pinned, Pair: gatePair(name, entry), KnownBad: entry.KnownBad,
		Ceiling: entry.Ceiling, Releases: make([]gateRelease, 0, len(entry.Releases)),
	}
	for _, release := range entry.Releases {
		hashes := make(map[string]string, len(release.Assets))
		for arch, asset := range release.Assets {
			hashes[arch] = asset.SHA256
		}
		result.Releases = append(result.Releases, gateRelease{Version: release.Version, Tag: release.Tag, Commit: release.Commit, Hashes: hashes})
	}
	return result
}

// RenderGate projects the shared catalogue into the Go admission-gate manifest.
// Scripts and pairs are derived metadata; release values and rules come only
// from the shared JSON source.
func RenderGate(data []byte) ([]byte, error) {
	catalog, err := decodeCatalog(data)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.WriteString("{\n  \"scripts\": {\n")
	for i, script := range gateScripts() {
		if i > 0 {
			out.WriteString(",\n")
		}
		out.WriteString("    ")
		out.WriteString("\"")
		out.WriteString(script.Engine)
		out.WriteString("\": \"")
		out.WriteString(script.Script)
		out.WriteString("\"")
	}
	out.WriteString("\n  },\n  \"components\": [\n")
	for i, name := range catalog.Keys {
		encoded, err := json.MarshalIndent(gateComponentOf(name, catalog.Values[name]), "", "  ")
		if err != nil {
			return nil, fmt.Errorf("encode gate component %q: %w", name, err)
		}
		if i > 0 {
			out.WriteString(",\n")
		}
		lines := bytes.Split(encoded, []byte{'\n'})
		out.WriteString("    ")
		out.Write(lines[0])
		for _, line := range lines[1:] {
			out.WriteString("\n    ")
			out.Write(line)
		}
	}
	out.WriteString("\n  ]\n}\n")
	return out.Bytes(), nil
}

// GenerateGate writes the deterministic admission-gate manifest.
func GenerateGate(sourcePath, outputPath string) error {
	data, err := os.ReadFile(sourcePath)
	if err != nil {
		return fmt.Errorf("read source catalogue: %w", err)
	}
	rendered, err := RenderGate(data)
	if err != nil {
		return fmt.Errorf("render gate manifest: %w", err)
	}
	if err := os.WriteFile(outputPath, rendered, 0o644); err != nil {
		return fmt.Errorf("write gate manifest: %w", err)
	}
	return nil
}
