package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestGeoDeletionAfterUploadBlocksApplyUntilRestored(t *testing.T) {
	xray := &geoCore{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}
	s, g := newGeoServer(t, "", xray)
	body := []byte("synthetic geo list")
	file := dto.NodeGeoFile{Name: "geosite.dat", Sha256: hexSum(body), Reader: "xray"}

	putAsset(t, s, file.Name, body)
	if err := os.Remove(filepath.Join(g.Dir, file.Name)); err != nil {
		t.Fatal(err)
	}

	rr := do(s, http.MethodPost, "/applyInbounds", geoPush(file), nil)
	var missing dto.GeoMissingResponse
	if err := json.NewDecoder(rr.Body).Decode(&missing); err != nil {
		t.Fatal(err)
	}
	if rr.Code != http.StatusConflict || missing.Error != "GEO_MISSING" || len(xray.notes) != 0 {
		t.Fatalf("deleted file apply: %d %+v notes=%v", rr.Code, missing, xray.notes)
	}

	putAsset(t, s, file.Name, body)
	rr = do(s, http.MethodPost, "/applyInbounds", geoPush(file), nil)
	if rr.Code != http.StatusOK || len(xray.notes) != 1 {
		t.Fatalf("restored file apply: %d %s notes=%v", rr.Code, rr.Body, xray.notes)
	}
}
