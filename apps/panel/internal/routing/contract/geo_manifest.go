package contract

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"unicode/utf16"
)

const GeoMaxFileBytes = 64 << 20

var ErrGeoManifestInvalid = errors.New("invalid geo manifest")

// GeoManifest is the complete, delivery-ready view of a node's geo files.
// It is shared by the view and provisioning layers so delivery does not
// import an HTTP view package.
type GeoManifest struct {
	Version string
	Files   []GeoFile
}

// GeoManifestRef is one set selected for a node. Version is the result of the
// caller's normal pin/current resolver; nil is deliberately an error for the
// strict delivery projection. Tags are the chain rule-sets required by the
// node's policies.
type GeoManifestRef struct {
	Set       GeoSet
	Version   *VersionRef
	ChainTags []string
}

// GeoManifestFiles resolves one selected set into its complete files. The
// callback keeps this contract usable by both views and provisioning without
// importing either layer.
type GeoManifestFiles func(context.Context, GeoManifestRef) ([]GeoFile, error)

// BuildGeoManifest performs the strict, delivery-side assembly from resolved
// refs and chain tags. It rejects missing versions and missing required chain
// files before returning a manifest.
func BuildGeoManifest(ctx context.Context, refs []GeoManifestRef, files GeoManifestFiles) (GeoManifest, error) {
	if files == nil {
		return GeoManifest{}, ErrGeoManifestInvalid
	}
	var all []GeoFile
	for _, ref := range refs {
		if ref.Set.Name == "" || ref.Version == nil {
			return GeoManifest{}, ErrGeoManifestInvalid
		}
		got, err := files(ctx, ref)
		if err != nil {
			return GeoManifest{}, err
		}
		for _, tag := range ref.ChainTags {
			name := ChainRuleSetFileName(ref.Set.Name, tag)
			found := false
			for _, file := range got {
				if file.Name == name {
					found = true
					break
				}
			}
			if !found {
				return GeoManifest{}, ErrGeoManifestInvalid
			}
		}
		all = append(all, got...)
	}
	return GeoManifestFromFiles(all)
}

// GeoManifestFromFiles validates a full file set and computes the same
// geoVersionOf value used by the public NodeGeo DTO.
func GeoManifestFromFiles(files []GeoFile) (GeoManifest, error) {
	out := slices.Clone(files)
	seen := make(map[string]struct{}, len(out))
	for _, file := range files {
		if file.Name == "" || file.Size < 0 || file.Size > GeoMaxFileBytes || !validGeoManifestSHA(file.Sha256) {
			return GeoManifest{}, ErrGeoManifestInvalid
		}
		if file.Reader != "xray" && file.Reader != "chain" {
			return GeoManifest{}, ErrGeoManifestInvalid
		}
		if _, ok := seen[file.Name]; ok {
			return GeoManifest{}, ErrGeoManifestInvalid
		}
		seen[file.Name] = struct{}{}
	}
	return GeoManifest{Version: GeoVersionOf(out), Files: out}, nil
}

// GeoVersionOf is the public, JSON-compatible version calculation. It does
// not validate files; callers preserving the historical read projection can
// use it while delivery uses GeoManifestFromFiles for strict validation.
func GeoVersionOf(files []GeoFile) string {
	lines := make([]string, 0, len(files))
	for _, file := range files {
		lines = append(lines, file.Name+" "+file.Sha256+"\n")
	}
	slices.SortFunc(lines, compareGeoManifestUTF16)
	sum := sha256.Sum256([]byte(strings.Join(lines, "")))
	return hex.EncodeToString(sum[:])[:12]
}

func validGeoManifestSHA(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func compareGeoManifestUTF16(a, b string) int {
	return slices.Compare(utf16.Encode([]rune(a)), utf16.Encode([]rune(b)))
}
