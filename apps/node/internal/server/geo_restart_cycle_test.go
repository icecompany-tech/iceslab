package server

import (
	"context"

	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
	"github.com/icecompany-tech/iceslab/apps/node/internal/geo"
	"github.com/icecompany-tech/iceslab/apps/node/internal/payload"
)

func TestGeoRestartCycleReportsAndClearsPending(t *testing.T) {
	root := t.TempDir()
	geoDir := filepath.Join(root, "geo")
	storePath := filepath.Join(root, "inbounds.json")
	body := []byte("restart synthetic geo")
	file := dto.NodeGeoFile{Name: "geosite.dat", Sha256: hexSum(body), Reader: "xray"}
	newServer := func(store string, xray *geoCore) *Server {
		s, err := New(Config{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Payload: &payload.Payload{}, Adapters: []core.CoreAdapter{xray}, InboundsStorePath: store, Geo: geo.NewStore(geoDir)})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	first := newServer(storePath, &geoCore{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}})
	putAsset(t, first, file.Name, body)
	if rr := do(first, http.MethodPost, "/applyInbounds", geoPush(file), nil); rr.Code != http.StatusOK {
		t.Fatalf("initial apply: %d", rr.Code)
	}
	checkStore := func() {
		t.Helper()
		saved, err := readPushStore(storePath)
		if err != nil || len(saved.Inbounds) != 1 || saved.Geo == nil || len(saved.Geo.Files) != 1 || saved.Geo.Files[0].Sha256 != file.Sha256 || saved.Geo.Files[0].Name != file.Name {
			t.Fatal("live apply did not persist the inbound and its Geo manifest")
		}
	}
	checkStore()
	if err := os.Remove(filepath.Join(geoDir, file.Name)); err != nil {
		t.Fatal(err)
	}

	second := newServer(storePath, &geoCore{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}})
	second.restoreFromStore(context.Background())
	if !healthOf(t, second).GeoRestorePending {
		t.Fatal("restart with missing file did not set pending")
	}
	putAsset(t, second, file.Name, body)
	if rr := do(second, http.MethodPost, "/applyInbounds", geoPush(file), nil); rr.Code != http.StatusOK || healthOf(t, second).GeoRestorePending {
		t.Fatalf("recovered apply: status=%d pending=%v", rr.Code, healthOf(t, second).GeoRestorePending)
	}

	checkStore()
	restored := &geoCore{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}
	third := newServer(storePath, restored)
	third.restoreFromStore(context.Background())
	if len(restored.applied) != 1 {
		t.Fatal("expected one restored inbound")
	}
	if healthOf(t, third).GeoRestorePending {
		t.Fatal("restart with restored file left pending set")
	}
}
