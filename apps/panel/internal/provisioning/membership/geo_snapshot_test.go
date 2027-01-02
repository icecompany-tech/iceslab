package membership

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	provisioning "github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/contract"
	routing "github.com/icecompany-tech/iceslab/apps/panel/internal/routing/contract"
)

type geoSnapshotStub struct {
	sets       []routing.GeoSet
	vers       map[uuid.UUID]routing.VersionRef
	files      map[string][]routing.GeoFile
	byErr      error
	versionErr error
}

func (s *geoSnapshotStub) ByNames(context.Context, []string) ([]routing.GeoSet, error) {
	return s.sets, s.byErr
}
func (s *geoSnapshotStub) Versions(context.Context, []uuid.UUID) (map[uuid.UUID]routing.VersionRef, error) {
	return s.vers, s.versionErr
}
func (s *geoSnapshotStub) FilesOf(_ context.Context, set routing.GeoSet, _ routing.VersionRef, _ []string) ([]routing.GeoFile, error) {
	return s.files[set.Name], nil
}

type geoPinStub struct {
	pins map[uuid.UUID]provisioning.Pin
	err  error
}

func (s geoPinStub) GeoPins(context.Context, uuid.UUID, []uuid.UUID) (map[uuid.UUID]provisioning.Pin, error) {
	return s.pins, s.err
}

func snapshotFile(name, sha string, size int) routing.GeoFile {
	return routing.GeoFile{Name: name, Sha256: sha, Size: size, Reader: "xray"}
}

func TestResolveGeoManifestUsesCurrentAndStrictChainTags(t *testing.T) {
	node := uuid.New()
	setID := uuid.New()
	sha := strings.Repeat("a", 64)
	set := routing.GeoSet{ID: setID, Name: "google", SourceType: "rule-list", Current: &routing.GeoVersion{Version: "v1", Sha256: sha, SizeBytes: 1}}
	stub := &geoSnapshotStub{sets: []routing.GeoSet{set}, files: map[string][]routing.GeoFile{
		"google": {snapshotFile("iceslab-google.dat", sha, 1), snapshotFile("iceslab-google.ads.json", strings.Repeat("b", 64), 2)},
	}}
	manifest, err := resolveGeoManifestReaders(t.Context(), stub, geoPinStub{}, node, map[string][]string{"google": {"ads"}})
	if err != nil {
		t.Fatal(err)
	}
	if manifest == nil || manifest.Version == "" || len(manifest.Files) != 2 {
		t.Fatalf("manifest=%+v", manifest)
	}
	missing, err := resolveGeoManifestReaders(t.Context(), &geoSnapshotStub{sets: []routing.GeoSet{set}, files: map[string][]routing.GeoFile{"google": {snapshotFile("iceslab-google.dat", sha, 1)}}}, geoPinStub{}, node, map[string][]string{"google": {"ads"}})
	if err == nil || missing != nil || !errors.Is(err, routing.ErrGeoManifestInvalid) {
		t.Fatalf("missing chain: manifest=%+v err=%v", missing, err)
	}
}

func TestResolveGeoManifestUsesPinAndRejectsMissingVersion(t *testing.T) {
	node, setID, pinVersion := uuid.New(), uuid.New(), uuid.New()
	currentSHA := strings.Repeat("a", 64)
	pinnedSHA := strings.Repeat("b", 64)
	set := routing.GeoSet{ID: setID, Name: "custom", SourceType: "builtin", Current: &routing.GeoVersion{Version: "current", Sha256: currentSHA, SizeBytes: 1}}
	stub := &geoSnapshotStub{sets: []routing.GeoSet{set}, vers: map[uuid.UUID]routing.VersionRef{pinVersion: {Version: "pinned", Sha256: pinnedSHA, SizeBytes: 2}}, files: map[string][]routing.GeoFile{"custom": {snapshotFile("custom.dat", pinnedSHA, 2)}}}
	manifest, err := resolveGeoManifestReaders(t.Context(), stub, geoPinStub{pins: map[uuid.UUID]provisioning.Pin{node: {VersionID: pinVersion}}}, node, map[string][]string{"custom": nil})
	if err != nil || manifest == nil || manifest.Files[0].Sha256 != pinnedSHA {
		t.Fatalf("pinned manifest=%+v err=%v", manifest, err)
	}
	stub.vers = nil
	if manifest, err := resolveGeoManifestReaders(t.Context(), stub, geoPinStub{pins: map[uuid.UUID]provisioning.Pin{node: {VersionID: pinVersion}}}, node, map[string][]string{"custom": nil}); err == nil || manifest != nil {
		t.Fatalf("missing pinned version accepted: manifest=%+v err=%v", manifest, err)
	}
}

func TestResolveGeoManifestNoRefsDoesNotTouchReaders(t *testing.T) {
	manifest, err := resolveGeoManifestReaders(t.Context(), nil, nil, uuid.New(), nil)
	if err != nil || manifest != nil {
		t.Fatalf("empty refs: manifest=%+v err=%v", manifest, err)
	}
}
