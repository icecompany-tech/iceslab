package server

import (
	"net/http"
	"net/netip"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/nativegre"
)

// Use the same pinned listener as the handler tests with the real kernel
// collector. The runner supplies an isolated namespace, never a node payload.
func TestNativeGRELinuxInventoryIsolatedMTLS(t *testing.T) {
	if os.Getenv("ICESLAB_GRE_INVENTORY_LAB") != "1" {
		t.Skip("requires isolated inventory runner")
	}
	id := nativeGRETestFence().NodeID
	source, err := nativegre.NewLinuxInventory(id)
	if err != nil {
		t.Fatal(err)
	}
	url, pinned, other := serveNativeGREInventory(t, Config{NativeGREInventory: source.Snapshot}, true)
	untrusted := pinned.Clone()
	untrusted.Certificates = other.Certificates
	rejected := nativeGREInventoryTestClient(t, untrusted, true)
	res, err := rejected.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	readNativeGREInventoryTestResponse(t, res, http.StatusForbidden)
	client := nativeGREInventoryTestClient(t, pinned, true)
	for _, rev := range []string{"1", "2"} {
		res, err = client.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		body := readNativeGREInventoryTestResponse(t, res, http.StatusOK)
		snap, err := nativegre.DecodeNativeGREInventory(body, id, time.Now().UTC())
		if err != nil || snap.Revision != rev || snap.NativeGREv1 || len(snap.Managed) != 0 ||
			!slices.Contains(snap.Resources.Addresses, netip.MustParseAddr("10.77.0.12")) ||
			!slices.Contains(snap.Resources.Tables, 61001) || !slices.Contains(snap.Resources.Priorities, 61002) {
			t.Fatal("mTLS snapshot missing isolated claims or improperly enabled forwarding")
		}
	}
}
