package server

import (
	"bytes"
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

func TestRestoreDefersIncompleteGeo(t *testing.T) {
	for _, mode := range []string{"missing", "tampered", "unavailable"} {
		t.Run(mode, func(t *testing.T) {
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

			if mode == "tampered" {
				body[0] ^= 1
				if err := os.WriteFile(filepath.Join(geoStore.Dir, file.Name), body, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "unavailable" {
				geoStore = nil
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
			if len(xray.applied) != 0 {
				t.Fatalf("restore with missing Geo file applied %d inbound configs, want 0", len(xray.applied))
			}
			if !healthOf(t, s).GeoRestorePending {
				t.Fatal("health did not report pending Geo restore")
			}
			after, err := os.ReadFile(storePath)
			if err != nil || !bytes.Equal(after, raw) {
				t.Fatal("restore changed saved request")
			}
		})
	}
}

func TestSuccessfulLiveApplyClearsGeoRestorePending(t *testing.T) {
	xray := &geoCore{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}
	s, _ := newGeoServer(t, "", xray)
	s.setGeoRestorePending(true)
	rr := do(s, "POST", "/applyInbounds", geoPush(), nil)
	if rr.Code != 200 {
		t.Fatalf("live apply: %d %s", rr.Code, rr.Body)
	}
	if healthOf(t, s).GeoRestorePending {
		t.Fatal("successful live apply did not clear pending Geo restore")
	}
}

func TestMissingGeoApplyKeepsGeoRestorePending(t *testing.T) {
	xray := &geoCore{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}
	s, _ := newGeoServer(t, "", xray)
	s.setGeoRestorePending(true)
	rr := do(s, "POST", "/applyInbounds", geoPush(dto.NodeGeoFile{
		Name: "geosite.dat", Sha256: hexSum([]byte("missing")), Reader: "xray",
	}), nil)
	if rr.Code != 409 || !healthOf(t, s).GeoRestorePending {
		t.Fatalf("missing Geo apply cleared pending: status=%d pending=%v", rr.Code, healthOf(t, s).GeoRestorePending)
	}
}

func TestSkippedLiveApplyKeepsGeoRestorePending(t *testing.T) {
	xray := &geoCore{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}
	s, _ := newGeoServer(t, "", xray)
	s.setGeoRestorePending(true)
	body, err := json.Marshal(dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{inboundFor("shadowsocks", "shadowsocks")}})
	if err != nil {
		t.Fatal(err)
	}
	rr := do(s, "POST", "/applyInbounds", body, nil)
	var ack dto.ApplyInboundsResponse
	if json.Unmarshal(rr.Body.Bytes(), &ack) != nil || ack.Skipped != 1 || ack.Applied != 0 {
		t.Fatal("expected one skipped inbound")
	}
	if rr.Code != 200 || !healthOf(t, s).GeoRestorePending {
		t.Fatalf("skipped apply cleared pending: %d pending=%v", rr.Code, healthOf(t, s).GeoRestorePending)
	}
}
