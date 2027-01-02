package contract

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestApplyInboundsMapsGeoRefusalOverMTLS(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		wantGeo    bool
	}{
		{name: "missing", code: "GEO_MISSING", wantGeo: true},
		{name: "unsupported", code: "GEO_UNSUPPORTED", wantGeo: true},
		{name: "ownership", code: "ENTRY_OWNERSHIP_CONFLICT", wantGeo: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newTransportTestPKI(t)
			address := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
				if r.TLS == nil || r.Method != http.MethodPost || r.URL.Path != "/applyInbounds" {
					t.Errorf("request was not the pinned mTLS apply: tls=%v method=%s path=%s", r.TLS != nil, r.Method, r.URL.Path)
				}
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":"` + tc.code + `"}`))
			})
			tr, db := p.transport(t, address)
			_, err := tr.ApplyInbounds(t.Context(), db.id, wire.ApplyInboundsRequest{})
			if tc.wantGeo {
				if !errors.Is(err, ErrInboundGeo) || !strings.Contains(err.Error(), tc.code) {
					t.Fatalf("error=%v, want ErrInboundGeo/%s", err, tc.code)
				}
				return
			}
			if !errors.Is(err, ErrInboundOwnership) || errors.Is(err, ErrInboundGeo) {
				t.Fatalf("error=%v, want ownership error only", err)
			}
		})
	}
}
