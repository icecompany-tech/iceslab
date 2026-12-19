package membership

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/google/uuid"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
)

var errGeoAssetSync = errors.New("geo asset synchronization failed")

// GeoAssetTransport is the narrow part of the node transport needed by an
// asset reconciler. It keeps this helper independent of worker registration.
type GeoAssetTransport interface {
	ListAssets(context.Context, uuid.UUID) ([]fleet.AssetFile, error)
	PutAsset(context.Context, uuid.UUID, string, []byte, string) (fleet.AssetFile, error)
}

// GeoAssetPayload loads bytes for one manifest entry. The callback is invoked
// only for a file absent from the node or whose SHA/size differs.
type GeoAssetPayload func(context.Context, routing.GeoFile) ([]byte, error)

// SyncGeoAssets lays out exactly the files needed by a routing snapshot. The
// node's current list is read first; unchanged files are not downloaded or
// written. Every uploaded response is checked against the manifest before the
// function returns.
func SyncGeoAssets(ctx context.Context, transport GeoAssetTransport, nodeID uuid.UUID, wanted []routing.GeoFile, payload GeoAssetPayload) error {
	if transport == nil || payload == nil || nodeID == uuid.Nil {
		return errGeoAssetSync
	}
	seen := make(map[string]struct{}, len(wanted))
	for _, file := range wanted {
		if !fleet.ValidAssetName(file.Name) || file.Size < 0 || file.Size > 64<<20 || !validGeoDigest(file.Sha256) {
			return fmt.Errorf("%w: invalid manifest", errGeoAssetSync)
		}
		if _, ok := seen[file.Name]; ok {
			return fmt.Errorf("%w: duplicate manifest", errGeoAssetSync)
		}
		seen[file.Name] = struct{}{}
	}
	current, err := transport.ListAssets(ctx, nodeID)
	if err != nil {
		return fmt.Errorf("%w: list node assets: %w", errGeoAssetSync, err)
	}
	byName := make(map[string]fleet.AssetFile, len(current))
	for _, file := range current {
		byName[file.Name] = file
	}
	for _, file := range wanted {
		if got, ok := byName[file.Name]; ok && got.Sha256 == file.Sha256 && got.Size == int64(file.Size) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%w: %w", errGeoAssetSync, err)
		}
		body, err := payload(ctx, file)
		if err != nil {
			return fmt.Errorf("%w: load manifest asset: %w", errGeoAssetSync, err)
		}
		sum := sha256.Sum256(body)
		if len(body) != file.Size || hex.EncodeToString(sum[:]) != file.Sha256 {
			return fmt.Errorf("%w: payload does not match manifest", errGeoAssetSync)
		}
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%w: %w", errGeoAssetSync, err)
		}
		got, err := transport.PutAsset(ctx, nodeID, file.Name, body, file.Sha256)
		if err != nil {
			return fmt.Errorf("%w: put node asset: %w", errGeoAssetSync, err)
		}
		if got.Name != file.Name || got.Sha256 != file.Sha256 || got.Size != int64(file.Size) {
			return fmt.Errorf("%w: node asset acknowledgement mismatch", errGeoAssetSync)
		}
	}
	return nil
}

func validGeoDigest(s string) bool {
	return len(s) == sha256.Size*2 && hexDigest(s)
}

func hexDigest(s string) bool {
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}
