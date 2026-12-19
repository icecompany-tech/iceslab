package membership

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
)

type geoAssetTransportStub struct {
	files           []fleet.AssetFile
	listErr, putErr error
	putReply        *fleet.AssetFile
	puts            []fleet.AssetFile
}

func (s *geoAssetTransportStub) ListAssets(context.Context, uuid.UUID) ([]fleet.AssetFile, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return append([]fleet.AssetFile(nil), s.files...), nil
}

func (s *geoAssetTransportStub) PutAsset(_ context.Context, _ uuid.UUID, name string, body []byte, sha string) (fleet.AssetFile, error) {
	if s.putErr != nil {
		return fleet.AssetFile{}, s.putErr
	}
	sum := sha256.Sum256(body)
	out := fleet.AssetFile{Name: name, Sha256: sha, Size: int64(len(body))}
	if sha != hex.EncodeToString(sum[:]) {
		return fleet.AssetFile{}, errors.New("stub hash mismatch")
	}
	s.puts = append(s.puts, out)
	if s.putReply != nil {
		return *s.putReply, nil
	}
	return out, nil
}

func geoManifestFile(name string, body []byte) routing.GeoFile {
	sum := sha256.Sum256(body)
	return routing.GeoFile{Name: name, Sha256: hex.EncodeToString(sum[:]), Size: len(body)}
}

func TestSyncGeoAssetsOnlyUploadsMissingOrChanged(t *testing.T) {
	nodeID := uuid.New()
	unchanged := []byte("same")
	changed := []byte("new content")
	missing := []byte("new file")
	unchangedFile := geoManifestFile("geosite.dat", unchanged)
	changedFile := geoManifestFile("geoip.dat", changed)
	missingFile := geoManifestFile("iceslab-mine.dat", missing)
	tr := &geoAssetTransportStub{files: []fleet.AssetFile{
		{Name: unchangedFile.Name, Sha256: unchangedFile.Sha256, Size: int64(len(unchanged))},
		{Name: changedFile.Name, Sha256: hex.EncodeToString(make([]byte, sha256.Size)), Size: int64(len(changed))},
	}}
	var loaded []string
	contents := map[string][]byte{changedFile.Name: changed, missingFile.Name: missing}
	err := SyncGeoAssets(t.Context(), tr, nodeID, []routing.GeoFile{unchangedFile, changedFile, missingFile}, func(_ context.Context, file routing.GeoFile) ([]byte, error) {
		loaded = append(loaded, file.Name)
		return contents[file.Name], nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 2 || loaded[0] != changedFile.Name || loaded[1] != missingFile.Name {
		t.Fatalf("loaded=%v, want only changed then missing", loaded)
	}
	if len(tr.puts) != 2 || tr.puts[0].Name != changedFile.Name || tr.puts[1].Name != missingFile.Name {
		t.Fatalf("puts=%+v", tr.puts)
	}
}

func TestSyncGeoAssetsRejectsPayloadAndAcknowledgementMismatch(t *testing.T) {
	nodeID := uuid.New()
	body := []byte("expected")
	file := geoManifestFile("geosite.dat", body)
	tr := &geoAssetTransportStub{}
	_, err := func() ([]byte, error) {
		return nil, SyncGeoAssets(t.Context(), tr, nodeID, []routing.GeoFile{file}, func(context.Context, routing.GeoFile) ([]byte, error) {
			return []byte("wrong"), nil
		})
	}()
	if !errors.Is(err, errGeoAssetSync) {
		t.Fatalf("payload error=%v, want sync error", err)
	}
	if len(tr.puts) != 0 {
		t.Fatalf("bad payload reached PUT: %+v", tr.puts)
	}
	wrong := fleet.AssetFile{Name: file.Name, Sha256: file.Sha256, Size: int64(file.Size + 1)}
	tr = &geoAssetTransportStub{putReply: &wrong}
	if err := SyncGeoAssets(t.Context(), tr, nodeID, []routing.GeoFile{file}, func(context.Context, routing.GeoFile) ([]byte, error) { return body, nil }); !errors.Is(err, errGeoAssetSync) {
		t.Fatalf("ack mismatch error=%v, want sync error", err)
	}
}

func TestSyncGeoAssetsPropagatesListPutAndContextErrors(t *testing.T) {
	nodeID := uuid.New()
	body := []byte("body")
	file := geoManifestFile("geosite.dat", body)
	listErr := errors.New("list failed")
	if err := SyncGeoAssets(t.Context(), &geoAssetTransportStub{listErr: listErr}, nodeID, nil, func(context.Context, routing.GeoFile) ([]byte, error) { return nil, nil }); !errors.Is(err, listErr) {
		t.Fatalf("list error=%v", err)
	}
	putErr := errors.New("put failed")
	tr := &geoAssetTransportStub{putErr: putErr}
	if err := SyncGeoAssets(t.Context(), tr, nodeID, []routing.GeoFile{file}, func(context.Context, routing.GeoFile) ([]byte, error) { return body, nil }); !errors.Is(err, putErr) {
		t.Fatalf("put error=%v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := SyncGeoAssets(ctx, &geoAssetTransportStub{}, nodeID, []routing.GeoFile{file}, func(context.Context, routing.GeoFile) ([]byte, error) { return body, nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("context error=%v", err)
	}
}

func TestSyncGeoAssetsRejectsInvalidManifest(t *testing.T) {
	tr := &geoAssetTransportStub{}
	bad := []routing.GeoFile{{Name: "geosite.dat", Sha256: "not-a-digest", Size: 1}}
	if err := SyncGeoAssets(t.Context(), tr, uuid.New(), bad, func(context.Context, routing.GeoFile) ([]byte, error) { return []byte("x"), nil }); !errors.Is(err, errGeoAssetSync) {
		t.Fatalf("invalid manifest error=%v", err)
	}
	if err := SyncGeoAssets(t.Context(), tr, uuid.New(), []routing.GeoFile{{Name: "geosite.dat", Sha256: strings.Repeat("a", 64), Size: 1}, {Name: "geosite.dat", Sha256: strings.Repeat("a", 64), Size: 1}}, func(context.Context, routing.GeoFile) ([]byte, error) { return []byte("x"), nil }); !errors.Is(err, errGeoAssetSync) {
		t.Fatalf("duplicate manifest error=%v", err)
	}
}

func TestSyncGeoAssetsStopsBeforeUpload(t *testing.T) {
	body := []byte("fixture")
	tr := &geoAssetTransportStub{}
	node := uuid.New()
	files := []routing.GeoFile{geoManifestFile("geosite.dat", body), geoManifestFile("../geoip.dat", body)}
	err := SyncGeoAssets(t.Context(), tr, node, files, func(context.Context, routing.GeoFile) ([]byte, error) {
		t.Fatal("payload read for invalid manifest")
		return nil, nil
	})
	if !errors.Is(err, errGeoAssetSync) {
		t.Fatal("unsafe file accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err = SyncGeoAssets(ctx, tr, node, files[:1], func(context.Context, routing.GeoFile) ([]byte, error) {
		cancel()
		return body, nil
	})
	if !errors.Is(err, context.Canceled) || len(tr.puts) != 0 {
		t.Fatal("did not stop before upload")
	}
}
