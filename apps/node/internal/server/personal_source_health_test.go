package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

type personalSourceHealthAdapter struct{ fakeAdapter }

func (*personalSourceHealthAdapter) Installed() bool { return true }
func (*personalSourceHealthAdapter) PersonalSourceIdentityMatches(core.User) bool {
	return true
}
func (*personalSourceHealthAdapter) ServesPersonalSource(string) bool                { return true }
func (*personalSourceHealthAdapter) AddUserOnSource(core.User, string, string) error { return nil }
func (*personalSourceHealthAdapter) WithdrawPersonalSource(core.User) error          { return nil }

func TestHealthReportsPersonalSourceCapabilityOnlyForXrayPersonalAdapter(t *testing.T) {
	xray := &personalSourceHealthAdapter{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}}
	if !personalSourceSupported([]core.CoreAdapter{xray}) {
		t.Fatal("Xray personal-source adapter was not recognized")
	}
	if personalSourceSupported([]core.CoreAdapter{&fakeAdapter{name: "xray", engine: "xray"}}) {
		t.Fatal("plain Xray adapter advertised personal source")
	}
	if personalSourceSupported([]core.CoreAdapter{xray, &fakeAdapter{name: "hysteria", engine: "hysteria"}}) != true {
		t.Fatal("non-Xray adapter changed Xray capability")
	}
}

func TestHealthWireCarriesPersonalSourceCapability(t *testing.T) {
	srv := newServerWith(t, &personalSourceHealthAdapter{fakeAdapter: fakeAdapter{name: "xray", engine: "xray"}})
	rr := httptest.NewRecorder()
	srv.routes().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("health status: %d", rr.Code)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	var supported bool
	if err := json.Unmarshal(body["personalSourceV1"], &supported); err != nil || !supported {
		t.Fatalf("personalSourceV1 = %s", body["personalSourceV1"])
	}
}
