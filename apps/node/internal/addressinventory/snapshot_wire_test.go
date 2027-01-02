package addressinventory

import (
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

// The panel's mTLS test consumes the same recorded reply. Keep the fixture
// inside apps/node so this test also runs with GOWORK=off in a node-only tree.
func TestAddressInventorySnapshotWireV1(t *testing.T) {
	if dto.AddressInventoryPath != "/v1/address-inventory" {
		t.Fatal("inventory route changed")
	}
	inv := Inventory{
		node:       uuid.MustParse("ad19fea4-430e-4d67-9e02-a7cbac82770e"),
		generation: uuid.MustParse("ebcd7f32-5882-4d20-83c5-226b03f35d64"),
		observers:  []reflector{{ID: "a"}, {ID: "b"}},
		collect: func(context.Context) ([]sourceAddress, []dto.AddressRoute, error) {
			return []sourceAddress{
				{interfaceName: "eth0", prefix: netip.MustParsePrefix("10.0.0.12/24"), kind: "host", up: true, probe: true},
				{interfaceName: "eth0", prefix: netip.MustParsePrefix("fd00::12/64"), kind: "host", up: true, probe: true},
				{interfaceName: "тест0", prefix: netip.MustParsePrefix("172.18.1.1/32"), kind: "tunnel"},
			}, []dto.AddressRoute{
				{Interface: "eth0", Destination: "0.0.0.0/0", Gateway: "10.0.0.1", Table: "254"},
				{Interface: "eth0", Destination: "fd00::/64", Table: "1024"},
			}, nil
		},
		observe: func(_ context.Context, r reflector, s sourceAddress) (netip.Addr, error) {
			if !s.probe {
				t.Error("attempted a probe on an ineligible source")
			}
			if s.prefix.Addr().Is4() {
				return netip.MustParseAddr("1.1.1.1"), nil
			}
			if r.ID == "b" {
				return netip.Addr{}, context.DeadlineExceeded
			}
			return netip.MustParseAddr("2606:4700:4700::1111"), nil
		},
	}
	snapshot, err := inv.refresh(t.Context(), 9007199254740993)
	if err != nil {
		t.Fatal(err)
	}
	inv.latest.Store(&snapshot)
	got, ok := inv.Snapshot()
	if !ok {
		t.Fatal("missing cached snapshot")
	}
	observed, err := time.Parse(time.RFC3339Nano, got.ObservedAt)
	if err != nil || observed.IsZero() || observed.UTC().Format(time.RFC3339Nano) != got.ObservedAt {
		t.Fatal("invalid inventory timestamp")
	}
	// Only wall time varies; identities, counter, negative results and route
	// ordering must be produced by the real collector and serializer.
	got.ObservedAt = "2026-12-26T08:00:12.123456789Z"
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	expected, err := os.ReadFile("testdata/address_snapshot_v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var node, fixture any
	if json.Unmarshal(raw, &node) != nil || json.Unmarshal(expected, &fixture) != nil || !reflect.DeepEqual(node, fixture) {
		t.Fatal("serialized snapshot differs from the panel's inventory v1 fixture")
	}
}
