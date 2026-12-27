package nativegre

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestInventoryForeignNAT(t *testing.T) {
	const start = `{"nftables":[{"metainfo":{"json_schema_version":1}},{"rule":{"family":"ip","table":"lab","chain":"post","expr":[`
	const end = `]}}]}`
	const valid = `{"snat":{"addr":"10.77.0.12"}}`
	a := netip.MustParseAddr("10.77.0.12")
	ips, err := inventorySNAT([]byte(start + valid + end))
	if err != nil || !slices.Equal(ips, []netip.Addr{a}) {
		t.Fatal("foreign SNAT missing")
	}
	const clamp = `{"mangle":{"key":{"tcp option":{"name":"maxseg","field":"size"}},"value":1360}}`
	if _, err := inventorySNAT([]byte(start + clamp + end)); err != nil {
		t.Fatal("MSS clamp rejected")
	}
	for _, bad := range []string{
		`{"mangle":{"key":{"payload":{"protocol":"ip","field":"saddr"}},"value":"10.77.0.11"}}`,
		`{"mangle":{"key":{"payload":{"base":"nh","offset":96,"len":32}},"value":123}}`,
		`{"mangle":{"key":{"tcp option":{"name":"maxseg","field":"size"},"other":1},"value":1360}}`,
		`{"masquerade":null}`, `{"xt":{}}`, `{"snat":{"addr":"10.77.0.12","addr":"10.77.0.11"}}`,
		`{"snat":{"addr":{"map":{}}}}`, `{"snat":{"addr":{"range":["10.77.0.11","10.77.0.12"]}}}`,
		`{"snat":null}`, `{"s\u006eat":{},"snat":{"addr":"10.77.0.12"}}`, `{"snat":{"addr":"::1"}}`,
	} {
		if got, err := inventorySNAT([]byte(start + valid + "," + bad + end)); err == nil || got != nil {
			t.Fatal("unrepresentable translation accepted")
		}
	}
	for _, bad := range []string{`{}`, `{"nftables":[]}`, `{"nftables":[null]}`, start + valid + end + "{}"} {
		if _, err := inventorySNAT([]byte(bad)); err == nil {
			t.Fatal("malformed ruleset accepted")
		}
	}
}

func testDiagnosticInventory(t *testing.T) *LinuxInventory {
	t.Helper()
	var st syscall.Stat_t
	if err := syscall.Stat("/proc/self/ns/net", &st); err != nil {
		t.Fatal(err)
	}
	return &LinuxInventory{
		local: Endpoint{NodeID: uuid.New(), Generation: uuid.New(), Namespace: st.Ino},
		gate:  make(chan struct{}, 1), now: time.Now,
		read: func(context.Context) (NativeGRELocalResources, error) {
			return NativeGRELocalResources{Addresses: []netip.Addr{}, Routes: []netip.Prefix{}, Tables: []uint32{255}, Priorities: []uint32{0},
				Tunnels: []NativeGRETunnelClaim{}, SNAT: []netip.Addr{}, AssignedSNAT: []netip.Addr{}}, nil
		},
	}
}

func TestInventoryRejectsIncompleteOrUnstableRead(t *testing.T) {
	for _, failure := range []string{"first", "second", "drift", "missing", "age", "cancel", "namespace", "overflow"} {
		t.Run(failure, func(t *testing.T) {
			s := testDiagnosticInventory(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if failure == "namespace" {
				s.local.Namespace++
			}
			if failure == "overflow" {
				s.revision = math.MaxInt64
			}
			original, initial := s.read, s.revision
			calls := 0
			s.read = func(c context.Context) (NativeGRELocalResources, error) {
				calls++
				r, err := original(c)
				if failure == "first" || failure == "second" && calls == 2 {
					return r, errors.New("interrupted")
				}
				if failure == "missing" {
					r.SNAT = nil
				}
				if calls == 2 {
					switch failure {
					case "drift":
						r.Tables = []uint32{1}
					case "age":
						s.now = func() time.Time { return time.Now().Add(NativeGREInventoryMaxAge) }
					case "cancel":
						cancel()
					}
				}
				return r, err
			}
			got, err := s.Snapshot(ctx)
			if err == nil || !reflect.DeepEqual(got, NativeGREInventory{}) || s.revision != initial {
				t.Fatal("published a partial read")
			}
			if (failure == "namespace" || failure == "overflow") && calls != 0 {
				t.Fatal("read despite rejected preconditions")
			}
		})
	}
}

func TestInventoryConcurrentSnapshots(t *testing.T) {
	s := testDiagnosticInventory(t)
	const requests = 12
	var wg sync.WaitGroup
	results := make(chan string, requests)
	for range requests {
		wg.Go(func() {
			snap, err := s.Snapshot(t.Context())
			if err != nil || snap.Generation != s.local.Generation || snap.NativeGREv1 || len(snap.Managed) != 0 {
				t.Error("unsafe diagnostic snapshot")
				return
			}
			results <- snap.Revision
		})
	}
	wg.Wait()
	close(results)
	seen := map[string]bool{}
	for rev := range results {
		seen[rev] = true
	}
	if len(seen) != requests || s.revision != requests {
		t.Fatal("snapshot revision reused")
	}
}

func TestLinuxInventoryIsolated(t *testing.T) {
	if os.Getenv("ICESLAB_GRE_INVENTORY_LAB") != "1" {
		t.Skip("requires isolated inventory runner")
	}
	id := uuid.New()
	s, err := NewLinuxInventory(id)
	if err != nil {
		t.Fatal(err)
	}
	for _, rev := range []string{"1", "2"} {
		snap, err := s.Snapshot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(snap)
		if err != nil {
			t.Fatal(err)
		}
		got, err := DecodeNativeGREInventory(raw, id, time.Now().UTC())
		if err != nil || got.Generation != s.local.Generation || got.NativeGREv1 || got.Revision != rev || len(got.Managed) != 0 {
			t.Fatal("invalid diagnostic snapshot")
		}
		r := got.Resources
		if !slices.Contains(r.Routes, netip.MustParsePrefix("10.80.0.0/32")) || slices.Contains(r.Routes, netip.MustParsePrefix("10.80.0.0/31")) {
			t.Fatal("unexpected NOPREFIXROUTE projection")
		}
		if !slices.Contains(r.Addresses, netip.MustParseAddr("10.77.0.11")) || !slices.Contains(r.Addresses, netip.MustParseAddr("10.77.0.12")) ||
			!slices.Contains(r.Routes, netip.MustParsePrefix("10.77.0.0/24")) || !slices.Contains(r.Routes, netip.MustParsePrefix("198.18.10.0/24")) ||
			!slices.Contains(r.Tables, 61001) || !slices.Contains(r.Priorities, 61002) || !slices.Contains(r.Priorities, 61003) || len(r.SNAT) != 0 {
			t.Fatal("kernel resources missing")
		}
	}
	checkIsolatedPartition(t, s.local)
}

// Only the address topology is simulated here. Verify the actual kernel
// RTN_LOCAL row on the dummy link separately from the ownership proof.
func checkIsolatedPartition(t *testing.T, local Endpoint) {
	t.Helper()
	ctx := t.Context()
	link, err := net.InterfaceByName("inv0")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := openGRENetlink(ctx, local.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.close()
	owner := inventoryOwner{index: link.Index}
	owner.drawing.Netlink.Tunnel.LocalInner = netip.MustParsePrefix("10.80.0.0/31")
	rp, err := readPartitionRoutes(ctx, conn, []inventoryOwner{owner})
	host := netip.MustParsePrefix("10.80.0.0/32")
	if err != nil || len(rp) != 2 || !slices.Equal(rp[1].Routes, []netip.Prefix{host}) || slices.Contains(rp[0].Routes, host) ||
		!slices.Contains(rp[0].Tables, 255) || len(rp[1].Tables) != 0 || !slices.Contains(rp[0].Routes, netip.MustParsePrefix("198.18.10.0/24")) {
		t.Fatalf("local route not isolated: %v", err)
	}
	owner.index++
	if got, err := readPartitionRoutes(ctx, conn, []inventoryOwner{owner}); err == nil || got != nil {
		t.Fatal("claim from a different interface accepted")
	}

	// The private, empty journal grants no ownership. No netlink writes
	// or authority callbacks are allowed during this diagnostic read.
	id := JournalIdentity{StoreID: uuid.New(), NodeID: local.NodeID, Namespace: local.Namespace}
	driver, err := namespaceNFTCommand(local.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	fence, err := NewLinuxNFTFence(local, id, driver, func(context.Context, Owner, Tunnel) (int, error) { return 0, ErrNativeGREConflict })
	if err != nil {
		t.Fatal(err)
	}
	routes, err := NewLinuxRPDB(local, id, func(context.Context, Endpoint, JournalIdentity, NetlinkPlan, int, RPDBAction) (func(), error) {
		return nil, ErrNativeGREConflict
	})
	if err != nil {
		t.Fatal(err)
	}
	links, err := NewLinuxGRELink(local, id, func(context.Context, Endpoint, JournalIdentity, Owner, Tunnel, GRELinkAction) (func(), error) {
		return nil, ErrNativeGREConflict
	})
	if err != nil {
		t.Fatal(err)
	}
	backend, err := NewLinuxNetlink(links, routes, &pathFixture{denied: true})
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := OpenRecoveredExecutor(ctx, local, backend, fence, initializeTestJournal(t, id), id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = runtime.Close(context.Background()) }()
	control, err := NewControl(runtime.Executor, func(context.Context, NativeGREFence) (Admission, error) { return Admission{}, ErrNativeGREUnready }, &fakeKernel{})
	if err != nil || control.InventorySource() == nil {
		t.Fatal("unbound inventory source")
	}
	for _, rev := range []string{"1", "2"} {
		if _, err := NewRecoveredLinuxInventory(runtime, routes); err != nil {
			t.Fatal(err)
		}
		source := control.InventorySource()
		if source == nil {
			t.Fatal("missing recovered inventory")
		}
		snap, err := source(ctx)
		if err != nil || snap.Revision != rev || snap.Generation != local.Generation || snap.NativeGREv1 || len(snap.Managed) != 0 ||
			!slices.Contains(snap.Resources.Routes, host) || !slices.Contains(snap.Resources.Priorities, 61002) {
			t.Fatalf("recovered inventory: %v", err)
		}
	}
	if err := runtime.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if snap, err := control.InventorySource()(ctx); err == nil || !reflect.DeepEqual(snap, NativeGREInventory{}) {
		t.Fatal("closed source returned a snapshot")
	}
}
