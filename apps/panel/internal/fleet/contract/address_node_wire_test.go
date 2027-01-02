package contract

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// TestAddressInventoryNodeWireV1 uses the node's collector golden as an
// untyped mTLS response. The two modules never import one another.
func TestAddressInventoryNodeWireV1(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "node", "internal", "addressinventory")
	if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
		t.Skip("standalone panel archive has no agent sources")
	}
	raw, err := os.ReadFile(filepath.Join(root, "testdata", "address_snapshot_v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	pki := newTransportTestPKI(t)
	replies := make(chan []byte, 1)
	addr := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.Method != "GET" || r.URL.RequestURI() != "/v1/address-inventory" {
			t.Error("wrong inventory endpoint or missing verified client")
		}
		select {
		case data := <-replies:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(data)
		default:
			t.Error("unexpected inventory request")
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	transport, db := pki.transport(t, addr)
	db.id = uuid.MustParse("ad19fea4-430e-4d67-9e02-a7cbac82770e")
	replies <- raw
	snapshot, err := transport.ReadAddressInventory(t.Context(), db.id)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.NodeID != db.id.String() || snapshot.Revision != "9007199254740993" || snapshot.ObservedAt != "2026-12-26T08:00:12.123456789Z" || len(snapshot.Addresses) != 3 || len(snapshot.Routes) != 2 || snapshot.Routes[1].Gateway != "" || snapshot.Routes[1].Table != "1024" {
		t.Fatal("snapshot lost identity, precision, addresses or route fields")
	}
	for i, state := range []string{"confirmed", "unverified", "excluded"} {
		if got := wire.AssessAddress(snapshot.Addresses[i], ""); got.State != state {
			t.Fatalf("address %d state %q, want %q", i, got.State, state)
		}
	}
	for _, tc := range []struct{ name, old, new string }{
		{"wrong node", db.id.String(), uuid.Nil.String()},
		{"observer alias", `"observer":"b"`, `"observer":"A"`},
		{"partial negative", `"publicIp":"",`, ""},
		{"cached IP on failure", `"publicIp":""`, `"publicIp":"2606:4700:4700::1111"`},
		{"null gateway", `"gateway":""`, `"gateway":null`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mutated := bytes.Replace(raw, []byte(tc.old), []byte(tc.new), 1)
			if bytes.Equal(mutated, raw) {
				t.Fatal("mutation not applied")
			}
			replies <- mutated
			got, err := transport.ReadAddressInventory(t.Context(), db.id)
			if !errors.Is(err, ErrAgentUnconfirmed) || !reflect.DeepEqual(got, wire.AddressSnapshot{}) {
				t.Fatalf("invalid snapshot not rejected atomically: %v", err)
			}
		})
	}
}
