package contract

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestAddressInventoryRegisteredMTLS(t *testing.T) {
	pki := newTransportTestPKI(t)
	type reply struct {
		status int
		body   string
	}
	responses := make(chan reply, 1)
	addr := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.Method != "GET" || r.URL.RequestURI() != "/v1/address-inventory" {
			t.Error("inventory must use the registered TLS client, GET and no query")
		}
		select {
		case out := <-responses:
			w.WriteHeader(out.status)
			_, _ = w.Write([]byte(out.body))
		default:
			t.Error("unexpected request")
			w.WriteHeader(500)
		}
	})
	tr, db := pki.transport(t, addr)
	const id = "b1078ea8-a562-4b3e-a945-c5fcd1f0b7fb"
	const address = `{"id":"` + id + `","interface":"eth0","localIp":"10.0.0.2","prefixLength":24,"kind":"host","up":true,"observations":[{"observer":"one","status":"ok","publicIp":"1.1.1.1"},{"observer":"two","status":"ok","publicIp":"1.1.1.1"}]}`
	const route = `{"interface":"eth0","destination":"0.0.0.0/0","gateway":"10.0.0.1","table":"main"}`
	body := `{"schema":1,"nodeId":"` + db.id.String() + `","generation":"bb8324d8-2e3e-4d9f-82e4-9666194e53fa","revision":"9007199254740993","observedAt":"2026-12-26T05:22:13.25Z","addresses":[` + address + `],"routes":[` + route + `]}`
	responses <- reply{200, body}
	s, err := tr.ReadAddressInventory(t.Context(), db.id)
	if err != nil || s.NodeID != db.id.String() || s.Revision != "9007199254740993" || len(s.Addresses) != 1 || len(s.Routes) != 1 || wire.AssessAddress(s.Addresses[0], "").State != "confirmed" {
		t.Fatalf("valid snapshot not accepted: %v", err)
	}
	empty := strings.Replace(strings.Replace(body, address, "", 1), route, "", 1)
	responses <- reply{200, empty}
	s, err = tr.ReadAddressInventory(t.Context(), db.id)
	if err != nil || s.Addresses == nil || s.Routes == nil || len(s.Addresses)+len(s.Routes) != 0 {
		t.Fatalf("empty replacement not accepted: %v", err)
	}
	for _, tc := range []struct{ name, old, new string }{
		{"empty", body, ""},
		{"over byte limit", body, body + strings.Repeat(" ", 1<<20)},
		{"trailing", body, body + "{}"},
		{"foreign", db.id.String(), uuid.NewString()},
		{"invalid generation", "bb8324d8-2e3e-4d9f-82e4-9666194e53fa", uuid.Nil.String()},
		{"duplicate schema", `"schema":1`, `"schema":2,"schema":1`},
		{"unsupported schema", `"schema":1`, `"schema":2`},
		{"noncanonical revision", "9007199254740993", "01"},
		{"zero revision", "9007199254740993", "0"},
		{"non RFC3339 hour", "T05:22", "T5:22"},
		{"non UTC", "05:22:13.25Z", "05:22:13+03:00"},
		{"unknown", `"routes":`, `"extra":[],"routes":`},
		{"null routes", `[` + route + `]`, `null`},
		{"null address", address, `null`},
		{"duplicate source", address, address + "," + strings.Replace(address, id, uuid.NewString(), 1)},
		{"duplicate ID", address, address + "," + strings.Replace(address, "10.0.0.2", "10.0.0.3", 1)},
		{"null bool", `"up":true`, `"up":null`},
		{"missing bool", `"up":true,`, ""},
		{"unknown kind", `"host"`, `"other"`},
		{"invalid prefix", `"prefixLength":24`, `"prefixLength":33`},
		{"wrong field case", `"up"`, `"Up"`},
		{"null probe", `"observer":"one"`, `"observer":null`},
		{"duplicate probe key", `"observer":"one"`, `"observer":"a","observer":"one"`},
		{"duplicate observer", `"two"`, `"ONE"`},
		{"missing publicIp", `,"publicIp":"1.1.1.1"`, ""},
		{"probe status", `"status":"ok"`, `"status":"unavailable"`},
		{"probe url", `"one"`, `"https://observer.invalid/test"`},
		{"unknown probe key", `"observer":"one"`, `"observer":"one","x":true`},
		{"duplicate route", route, route + "," + route},
		{"missing route table", `,"table":"main"`, ""},
		{"null gateway", `"10.0.0.1"`, "null"},
		{"gateway family", "10.0.0.1", "::1"},
		{"invalid route", "0.0.0.0/0", "0.0.0.1/0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := strings.Replace(body, tc.old, tc.new, 1)
			if bad == body {
				t.Fatal("fixture did not change")
			}
			responses <- reply{200, bad}
			got, err := tr.ReadAddressInventory(t.Context(), db.id)
			if !errors.Is(err, ErrAgentUnconfirmed) || got.NodeID != "" || got.Addresses != nil || got.Routes != nil {
				t.Fatalf("invalid reply not refused atomically: %v", err)
			}
		})
	}
	responses <- reply{404, ""}
	if _, err := tr.ReadAddressInventory(t.Context(), db.id); !errors.Is(err, ErrAgentUnsupported) {
		t.Fatalf("legacy response: %v", err)
	}
	other := newTransportTestPKI(t)
	db.target.CertPem = other.ca.certPEM
	if _, err := tr.ReadAddressInventory(t.Context(), db.id); !errors.Is(err, ErrAgentUnconfirmed) {
		t.Fatalf("untrusted agent: %v", err)
	}
}
