package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestGeoSameLengthTamperRefusesApplyUntilReuploaded(t *testing.T) {
	xray := &geoCore{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}
	s, g := newGeoServer(t, "", xray)
	valid := []byte("synthetic geo list")
	file := dto.NodeGeoFile{Name: "geosite.dat", Sha256: hexSum(valid), Reader: "xray"}
	putAsset(t, s, file.Name, valid)

	tampered := []byte("synthetic geo lost")
	if len(tampered) != len(valid) {
		t.Fatal("test tamper must preserve file length")
	}
	if err := os.WriteFile(filepath.Join(g.Dir, file.Name), tampered, 0o644); err != nil {
		t.Fatal(err)
	}
	rr := do(s, http.MethodPost, "/applyInbounds", geoPush(file), nil)
	var missing dto.GeoMissingResponse
	if err := json.NewDecoder(rr.Body).Decode(&missing); err != nil {
		t.Fatal(err)
	}
	if rr.Code != http.StatusConflict || missing.Error != "GEO_MISSING" || len(xray.notes) != 0 {
		t.Fatalf("tampered apply: %d %+v notes=%v", rr.Code, missing, xray.notes)
	}

	putAsset(t, s, file.Name, valid)
	rr = do(s, http.MethodPost, "/applyInbounds", geoPush(file), nil)
	if rr.Code != http.StatusOK || len(xray.notes) != 1 {
		t.Fatalf("reuploaded apply: %d %s notes=%v", rr.Code, rr.Body, xray.notes)
	}
}
