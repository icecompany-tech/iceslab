package contract

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
)

var errGeoPayload = errors.New("geo asset does not match its manifest")

// Payload rebuilds one file selected by FilesOf using the same version.
// Read the source through the caller's store so a cached index cannot mask
// a missing or corrupt blob in the delivery snapshot.
func (g *GeoSets) Payload(ctx context.Context, file GeoFile) ([]byte, error) {
	blob, err := g.store.blob(ctx, file.VersionSha)
	if err != nil {
		return nil, err
	}
	return verifiedGeoPayload(blob, file)
}

func verifiedGeoPayload(blob []byte, file GeoFile) ([]byte, error) {
	source := sha256.Sum256(blob)
	if file.VersionSha != hex.EncodeToString(source[:]) || file.Size < 0 || file.Size > 64<<20 {
		return nil, errGeoPayload
	}
	switch file.Reader {
	case "xray":
		if len(blob) != file.Size || file.Sha256 != file.VersionSha {
			return nil, errGeoPayload
		}
		return blob, nil
	case "chain":
		if (file.ChainKind != "geosite" && file.ChainKind != "geoip") || file.ChainTag == "" || file.Name != ChainRuleSetFileName(file.SetName, file.ChainTag) {
			return nil, errGeoPayload
		}
		index, err := ParseGeoDat(blob, file.ChainKind)
		if err != nil {
			return nil, errGeoPayload
		}
		raw, found, err := index.RuleSet(blob, file.ChainTag)
		if err != nil || !found || len(raw) != file.Size {
			return nil, errGeoPayload
		}
		digest := sha256.Sum256(raw)
		if hex.EncodeToString(digest[:]) != file.Sha256 {
			return nil, errGeoPayload
		}
		return raw, nil
	default:
		return nil, errGeoPayload
	}
}
