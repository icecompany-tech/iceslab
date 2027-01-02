package server

import (
	"context"
	"net/http"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestGeoEmptyManifestClearsOnlyAfterSuccessfulApply(t *testing.T) {
	xray := &geoCore{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}
	s, g := newGeoServer(t, "", xray)
	body := []byte("synthetic geo list")
	file := dto.NodeGeoFile{Name: "geosite.dat", Sha256: hexSum(body), Reader: "xray"}

	putAsset(t, s, file.Name, body)
	if rr := do(s, http.MethodPost, "/applyInbounds", geoPush(file), nil); rr.Code != http.StatusOK {
		t.Fatalf("initial geo apply: %d %s", rr.Code, rr.Body)
	}

	s.applyPush(context.Background(), dto.ApplyInboundsRequest{Inbounds: []dto.InboundDto{inboundFor("xray", "xray")}})
	if files, _ := g.List(); len(files) != 1 {
		t.Fatalf("nil Geo manifest changed files: %+v", files)
	}

	rr := do(s, http.MethodPost, "/applyInbounds", geoPush(), nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("empty geo apply: %d %s", rr.Code, rr.Body)
	}
	if files, _ := g.List(); len(files) != 0 {
		t.Fatalf("empty Geo manifest did not clear files: %+v", files)
	}
}
