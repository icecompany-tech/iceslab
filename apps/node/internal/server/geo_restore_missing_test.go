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

func TestRestoreContinuesWhenSavedGeoFileIsMissing(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "inbounds.json")
	geoStore := geo.NewStore(filepath.Join(dir, "geo"))
	xray := &geoCore{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}
	body := []byte("saved synthetic geo")
	file := dto.NodeGeoFile{Name: "geosite.dat", Sha256: hexSum(body), Reader: "xray"}
	if err := os.MkdirAll(geoStore.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	stored := storeFile{ApplyInboundsRequest: dto.ApplyInboundsRequest{
		Inbounds: []dto.InboundDto{inboundFor("xray", "xray")},
		Geo:      &dto.NodeGeo{Version: "saved", Files: []dto.NodeGeoFile{file}},
	}}
	raw, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(storePath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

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
	s.restoreFromStore(context.Background())
	if len(xray.applied) != 1 {
		t.Fatalf("restore with missing Geo file applied %d inbound configs, want 1", len(xray.applied))
	}
}
