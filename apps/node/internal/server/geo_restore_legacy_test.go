package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
	"github.com/icecompany-tech/iceslab/apps/node/internal/geo"
	"github.com/icecompany-tech/iceslab/apps/node/internal/payload"
)

func writeRestoreFixture(t *testing.T, storePath string, request dto.ApplyInboundsRequest) {
	t.Helper()
	raw, err := json.Marshal(storeFile{ApplyInboundsRequest: request})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(storePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func restoreFixtureServer(t *testing.T, storePath string, geoStore *geo.Store, xray *geoCore) *Server {
	t.Helper()
	s, err := New(Config{
		Logger:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		Payload:           &payload.Payload{},
		Adapters:          []core.CoreAdapter{xray},
		InboundsStorePath: storePath,
		Geo:               geoStore,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRestoreSavedInboundWithoutGeoRemainsApplicable(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "inbounds.json")
	xray := &geoCore{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}
	writeRestoreFixture(t, storePath, dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{inboundFor("xray", "xray")}})
	s := restoreFixtureServer(t, storePath, nil, xray)
	s.restoreFromStore(context.Background())
	if len(xray.applied) != 1 || healthOf(t, s).GeoRestorePending {
		t.Fatalf("legacy restore applied=%d pending=%v", len(xray.applied), healthOf(t, s).GeoRestorePending)
	}
}

func TestRestoreSavedInboundWithValidGeoRemainsApplicable(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "inbounds.json")
	geoStore := geo.NewStore(filepath.Join(dir, "geo"))
	body := []byte("valid saved geo")
	file := dto.NodeGeoFile{Name: "geosite.dat", Sha256: hexSum(body), Reader: "xray"}
	if err := os.MkdirAll(geoStore.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(geoStore.Dir, file.Name), body, 0o600); err != nil {
		t.Fatal(err)
	}
	writeRestoreFixture(t, storePath, dto.ApplyInboundsRequest{
		Inbounds: []dto.InboundDto{inboundFor("xray", "xray")},
		Geo:      &dto.NodeGeo{Version: "saved", Files: []dto.NodeGeoFile{file}},
	})
	xray := &geoCore{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}
	s := restoreFixtureServer(t, storePath, geoStore, xray)
	s.restoreFromStore(context.Background())
	if len(xray.applied) != 1 || len(xray.notes) != 1 || healthOf(t, s).GeoRestorePending {
		t.Fatalf("valid Geo restore applied=%d notes=%v pending=%v", len(xray.applied), xray.notes, healthOf(t, s).GeoRestorePending)
	}
}
