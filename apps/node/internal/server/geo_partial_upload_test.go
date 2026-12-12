package server

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestGeoPartialUploadRefusesThenAcceptsCompleteSet(t *testing.T) {
	xray := &geoCore{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}
	s, _ := newGeoServer(t, "", xray)
	site := []byte("synthetic site list")
	mine := []byte("synthetic mine list")
	files := []dto.NodeGeoFile{
		{Name: "geosite.dat", Sha256: hexSum(site), Reader: "xray"},
		{Name: "iceslab-mine.dat", Sha256: hexSum(mine), Reader: "xray"},
	}

	putAsset(t, s, files[0].Name, site)
	rr := do(s, http.MethodPost, "/applyInbounds", geoPush(files...), nil)
	var missing dto.GeoMissingResponse
	if err := json.NewDecoder(rr.Body).Decode(&missing); err != nil {
		t.Fatal(err)
	}
	if rr.Code != http.StatusConflict || missing.Error != "GEO_MISSING" || len(missing.Files) != 1 || missing.Files[0] != files[1].Name {
		t.Fatalf("partial apply: %d %+v", rr.Code, missing)
	}
	if len(xray.notes) != 0 {
		t.Fatalf("partial upload reached core: %v", xray.notes)
	}

	putAsset(t, s, files[1].Name, mine)
	rr = do(s, http.MethodPost, "/applyInbounds", geoPush(files...), nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("complete apply: %d %s", rr.Code, rr.Body)
	}
	want := "geosite.dat=" + hexSum(site) + ",iceslab-mine.dat=" + hexSum(mine)
	if len(xray.notes) != 1 || xray.notes[0] != want {
		t.Fatalf("complete upload note %v, want %s", xray.notes, want)
	}
}
