package server

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestWrongGeoShaPreservesExistingFileAndConfiguration(t *testing.T) {
	xray := &geoCore{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}
	s, _ := newGeoServer(t, "", xray)
	valid := []byte("valid synthetic geo list")
	file := dto.NodeGeoFile{Name: "geosite.dat", Sha256: hexSum(valid), Reader: "xray"}

	putAsset(t, s, "geosite.dat", valid)
	if rr := do(s, http.MethodPost, "/applyInbounds", geoPush(file), nil); rr.Code != http.StatusOK {
		t.Fatalf("initial apply: %d %s", rr.Code, rr.Body)
	}

	wrong := []byte("replacement with wrong digest")
	rr := do(s, http.MethodPut, "/assets/geosite.dat", wrong, map[string]string{
		"X-Content-Sha256": hexSum([]byte("different")),
	})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("wrong SHA upload: %d %s", rr.Code, rr.Body)
	}

	rr = do(s, http.MethodGet, "/assets", nil, nil)
	var assets dto.GeoAssetsResponse
	if err := json.NewDecoder(rr.Body).Decode(&assets); err != nil {
		t.Fatal(err)
	}
	if rr.Code != http.StatusOK || len(assets.Files) != 1 || assets.Files[0].Sha256 != hexSum(valid) {
		t.Fatalf("existing asset changed after wrong SHA: %d %+v", rr.Code, assets)
	}

	before := len(xray.notes)
	if rr := do(s, http.MethodPost, "/applyInbounds", geoPush(file), nil); rr.Code != http.StatusOK {
		t.Fatalf("reapply preserved configuration: %d %s", rr.Code, rr.Body)
	}
	if len(xray.notes) != before+1 || xray.notes[len(xray.notes)-1] != "geosite.dat="+hexSum(valid) {
		t.Fatalf("reapply used changed geo: %v", xray.notes)
	}
}
