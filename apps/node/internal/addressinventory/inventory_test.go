package addressinventory

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

func TestAddressInventoryReobservesAfterNetworkChangeAndPeriodically(t *testing.T) {
	a := sourceAddress{interfaceName: "eth0", prefix: netip.MustParsePrefix("10.0.0.10/24"), kind: "host", up: true, probe: true}
	b := sourceAddress{interfaceName: "eth1", prefix: netip.MustParsePrefix("10.1.0.10/24"), kind: "host", up: true, probe: true}
	var phase atomic.Int32
	watcher := make(chan func(), 1)
	i := &Inventory{
		node: uuid.New(), generation: uuid.New(), interval: 300 * time.Millisecond,
		observers: []reflector{{ID: "a"}, {ID: "b"}},
		watch: func(ctx context.Context, changed func()) {
			watcher <- changed
			<-ctx.Done()
		},
		collect: func(context.Context) ([]sourceAddress, []dto.AddressRoute, error) {
			if phase.Load() >= 1 {
				return []sourceAddress{a}, nil, nil
			}
			return []sourceAddress{a, b}, nil, nil
		},
		observe: func(_ context.Context, r reflector, s sourceAddress) (netip.Addr, error) {
			if phase.Load() == 1 && r.ID == "b" {
				return netip.Addr{}, errors.New("reflector unavailable")
			}
			if phase.Load() == 2 || s.interfaceName == "eth1" {
				return netip.MustParseAddr("198.51.100.8"), nil
			}
			return netip.MustParseAddr("192.0.2.8"), nil
		},
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	go i.Run(ctx, slog.Default())
	event := <-watcher
	one := waitRevision(t, i, "1")
	if len(one.Addresses) != 2 || one.Routes == nil || one.NodeID != i.node.String() ||
		one.Generation != i.generation.String() || one.Addresses[0].ID == one.Addresses[1].ID ||
		one.Addresses[0].Observations[0].PublicIP == one.Addresses[1].Observations[0].PublicIP {
		t.Fatalf("unexpected startup snapshot: %+v", one)
	}
	one.Addresses[0].Observations[0].PublicIP = "mutated"
	cached, _ := i.Snapshot()
	if cached.Addresses[0].Observations[0].PublicIP == "mutated" {
		t.Fatal("reader mutated shared observations")
	}
	phase.Store(1)
	event()
	two := waitRevision(t, i, "2")
	if len(two.Addresses) != 1 || two.Addresses[0].ID != one.Addresses[0].ID ||
		two.Addresses[0].Observations[1] != (dto.AddressProbe{Observer: "b", Status: "unavailable"}) {
		t.Fatalf("event reused a prior IP or source: %+v", two)
	}
	phase.Store(2)
	three := waitRevision(t, i, "3")
	if len(three.Addresses) != 1 || three.Addresses[0].ID != one.Addresses[0].ID ||
		three.Addresses[0].Observations[0].PublicIP != "198.51.100.8" ||
		three.Addresses[0].Observations[1].PublicIP != "198.51.100.8" {
		t.Fatalf("periodic refresh missed changed NAT: %+v", three)
	}
}

func waitRevision(t *testing.T, i *Inventory, revision string) dto.AddressSnapshot {
	t.Helper()
	timeout := time.NewTimer(4 * time.Second)
	defer timeout.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		if s, ok := i.Snapshot(); ok && s.Revision == revision {
			return s
		}
		select {
		case <-ticker.C:
		case <-timeout.C:
			t.Fatalf("revision %s did not appear", revision)
		}
	}
}

func TestAddressSnapshotNoReflectorsContainsEmptyArrays(t *testing.T) {
	i := &Inventory{node: uuid.New(), generation: uuid.New(), collect: func(context.Context) ([]sourceAddress, []dto.AddressRoute, error) {
		return []sourceAddress{{interfaceName: "eth0", prefix: netip.MustParsePrefix("10.0.0.7/24"), probe: true}}, nil, nil
	}}
	got, err := i.refresh(t.Context(), 1)
	if err != nil || got.Routes == nil || len(got.Addresses) != 1 || got.Addresses[0].Observations == nil {
		t.Fatalf("snapshot has missing arrays: %+v, %v", got, err)
	}
}

func TestAddressInventoryEscapesKernelNamesOnlyOnWire(t *testing.T) {
	const unusual = "a\\б"
	const encoded = "ifname:615cd0b1"
	nameCases := map[string]string{
		"eth0":                     "eth0",
		unusual:                    encoded,
		encoded:                    "ifname:69666e616d653a3631356364306231",
		"raw\xff":                  "ifname:726177ff",
		strings.Repeat("x", 15):    strings.Repeat("x", 15),
		strings.Repeat("\xff", 15): "ifname:" + strings.Repeat("ff", 15),
	}
	for name, want := range nameCases {
		if got := interfaceLabel(name); got != want || len(got) > 64 || strings.ContainsAny(got, "/\\") {
			t.Errorf("interface label %q = %q, want %q", name, got, want)
		}
	}
	addr := sourceAddress{interfaceName: unusual, prefix: netip.MustParsePrefix("10.0.0.7/24"), kind: "host", up: true, probe: true}
	node := uuid.New()
	i := &Inventory{
		node: node, generation: uuid.New(), observers: []reflector{{ID: "a"}, {ID: "b"}},
		collect: func(context.Context) ([]sourceAddress, []dto.AddressRoute, error) {
			return []sourceAddress{addr}, nil, nil
		},
		observe: func(_ context.Context, _ reflector, source sourceAddress) (netip.Addr, error) {
			if source != addr {
				return netip.Addr{}, errors.New("probe binding no longer points to the original interface")
			}
			return netip.MustParseAddr("192.0.2.8"), nil
		},
	}
	snapshot, err := i.refresh(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	a := snapshot.Addresses[0]
	if a.Interface != encoded || a.ID != uuid.NewSHA1(node, []byte(unusual+"\x00"+"10.0.0.7")).String() {
		t.Fatalf("unexpected interface label or source ID: %+v", a)
	}
	for _, p := range a.Observations {
		if p.Status != "ok" {
			t.Fatal("source binding changed during serialization")
		}
	}
}
