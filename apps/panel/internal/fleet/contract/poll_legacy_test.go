package contract

import (
	"io"
	"net/http"
	"testing"
)

func TestPollHealthLegacyJSONDefaultsGeoRestorePendingFalse(t *testing.T) {
	pki := newTransportTestPKI(t)
	addr := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			t.Errorf("unexpected path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"status":"ok","cores":[],"chain":{"running":true,"reservedPorts":[]}}`)
	})
	transport, db := pki.transport(t, addr)
	health, err := transport.PollHealth(t.Context(), db.id)
	if err != nil {
		t.Fatal(err)
	}
	if health.GeoRestorePending {
		t.Fatal("legacy health JSON enabled geo restore unexpectedly")
	}
	if health.Status != "ok" || health.Cores == nil || health.Chain == nil || !health.Chain.Running {
		t.Fatalf("legacy health fields not decoded: status=%q cores=%v chain=%v", health.Status, health.Cores, health.Chain)
	}
}
