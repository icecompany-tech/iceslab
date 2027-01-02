package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestAssetsGetRefreshesSameLengthFileWithNewMtime(t *testing.T) {
	s, g := newGeoServer(t, "")
	first := []byte("first synthetic geo")
	second := []byte("second synthetic go")
	if len(first) != len(second) {
		t.Fatal("test bodies must have equal length")
	}
	putAsset(t, s, "geosite.dat", first)

	get := func() dto.GeoFileDto {
		rr := do(s, http.MethodGet, "/assets", nil, nil)
		var assets dto.GeoAssetsResponse
		if err := json.NewDecoder(rr.Body).Decode(&assets); err != nil {
			t.Fatal(err)
		}
		if rr.Code != http.StatusOK || len(assets.Files) != 1 {
			t.Fatalf("GET /assets: %d %+v", rr.Code, assets)
		}
		return assets.Files[0]
	}
	if got := get(); got.Sha256 != hexSum(first) {
		t.Fatalf("initial SHA %q, want %q", got.Sha256, hexSum(first))
	}

	path := filepath.Join(g.Dir, "geosite.dat")
	if err := os.WriteFile(path, second, 0o644); err != nil {
		t.Fatal(err)
	}
	newMtime := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(path, newMtime, newMtime); err != nil {
		t.Fatal(err)
	}
	if got := get(); got.Sha256 != hexSum(second) {
		t.Fatalf("refreshed SHA %q, want %q", got.Sha256, hexSum(second))
	}
}
