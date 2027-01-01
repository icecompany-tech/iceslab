package nativegre

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
)

var errRPDBFixture = errors.New("synthetic RPDB failure")

type rpdbWrite struct {
	add bool
	obj rpdbObject
}

type rpdbFake struct {
	t             *testing.T
	held          bool
	objects       map[rpdbObject]struct{}
	writes        []rpdbWrite
	failAt        int
	loseACK       bool
	denied        bool
	badTunnel     bool
	ingressRename string
	ingressErr    error
	ingressCalls  int
	readCalls     int
	authority     []RPDBAction
	expireOnWrite bool
	detachedIIF   string
}

func (r *rpdbFake) verifyTunnel(_ context.Context, _ NetlinkPlan, alias string, index int, _ bool) error {
	if !r.held || alias == "" || index != 92 {
		r.t.Fatal("incorrect tunnel verification scope")
	}
	if r.badTunnel {
		return ErrNativeGREConflict
	}
	return nil
}

func (r *rpdbFake) ingress(_ context.Context, origin SelectorOrigin) (string, error) {
	r.ingressCalls++
	if origin.Local {
		return "lo", nil
	}
	if r.ingressErr != nil {
		return "", r.ingressErr
	}
	if r.ingressRename != "" {
		return r.ingressRename, nil
	}
	return fmt.Sprintf("test-%d", origin.Interface), nil
}

func (r *rpdbFake) inventory(ctx context.Context, scope rpdbScope) (map[rpdbObject]struct{}, error) {
	if !r.held {
		r.t.Fatal("inventory without authority")
	}
	r.readCalls++
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	result := make(map[rpdbObject]struct{})
	for object := range r.objects {
		if object.rule && (scope.tables[object.match.Table] || scope.priorities[object.match.Priority]) ||
			!object.rule && scope.tables[object.route.Table] {
			if object.rule && object.iif == r.detachedIIF && !scope.allowDetachedIngress {
				return nil, ErrNativeGREConflict
			}
			result[object] = struct{}{}
		}
	}
	return result, nil
}

func (r *rpdbFake) change(ctx context.Context, object rpdbObject, add bool) error {
	if !r.held {
		r.t.Fatal("write without authority")
	}
	r.writes = append(r.writes, rpdbWrite{add, object})
	failed := r.failAt == len(r.writes)
	if failed && !r.loseACK {
		return r.writeError(ctx)
	}
	_, exists := r.objects[object]
	if exists == add {
		r.t.Fatal("attempt to replace or blindly delete an object")
	}
	if add {
		r.objects[object] = struct{}{}
	} else {
		delete(r.objects, object)
	}
	if failed {
		return r.writeError(ctx)
	}
	return nil
}

func (r *rpdbFake) writeError(ctx context.Context) error {
	if r.expireOnWrite {
		<-ctx.Done()
		return ctx.Err()
	}
	return errRPDBFixture
}

func (r *rpdbFake) close() {
	if !r.held {
		r.t.Fatal("released scope before closing kernel adapter")
	}
}

func rpdbFixture(t *testing.T, side Side) (*LinuxRPDB, *rpdbFake, NetlinkPlan) {
	t.Helper()
	return rpdbFixtureAt(t, side, uuid.MustParse("47eac889-3089-4f91-95f8-bf250c8c36b5"))
}

func rpdbFixtureAt(t *testing.T, side Side, storeID uuid.UUID) (*LinuxRPDB, *rpdbFake, NetlinkPlan) {
	t.Helper()
	f := testFixture()
	localObs, peer := f.entry, f.exit
	if side == ExitSide {
		localObs, peer = peer, localObs
	}
	drawing, err := Compile(f.plan, f.pair, localObs, peer.Claims, f.now)
	if err != nil {
		t.Fatal(err)
	}
	return rpdbForPlan(t, drawing.Netlink, storeID)
}
func rpdbForPlan(t *testing.T, plan NetlinkPlan, storeID uuid.UUID) (*LinuxRPDB, *rpdbFake, NetlinkPlan) {
	t.Helper()
	local := Endpoint{Namespace: plan.Owner.Namespace, NodeID: plan.Owner.NodeID, Generation: plan.Owner.Generation}
	id := JournalIdentity{StoreID: storeID, NodeID: local.NodeID, Namespace: local.Namespace}
	r := &rpdbFake{t: t, objects: make(map[rpdbObject]struct{})}
	backend, err := NewLinuxRPDB(local, id, func(_ context.Context, current Endpoint, storage JournalIdentity, _ NetlinkPlan, index int, action RPDBAction) (func(), error) {
		if current != local || storage != id || index != 92 || r.held {
			t.Fatal("unexpected authority scope")
		}
		if r.denied {
			return nil, ErrNativeGREUnready
		}
		r.authority = append(r.authority, action)
		r.held = true
		return func() { r.held = false }, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	backend.open = func(_ context.Context, namespace uint64) (rpdbDriver, error) {
		if namespace != local.Namespace || !r.held {
			t.Fatal("kernel opened outside authorized namespace")
		}
		return r, nil
	}
	return backend, r, plan
}

func TestRPDBStagesAndRemovesInSafeOrder(t *testing.T) {
	for _, side := range []Side{EntrySide, ExitSide} {
		t.Run(fmt.Sprint(side), func(t *testing.T) {
			backend, driver, plan := rpdbFixture(t, side)
			ctx := t.Context()
			// Unrelated main-table activity remains untouched.
			main := routeRPDBObject(Route{Table: 254, Kind: TunnelRoute, Destination: defaultIPv4}, 4)
			driver.objects[main] = struct{}{}
			if err := backend.PrepareOwnedRoutes(ctx, plan, 92); err != nil {
				t.Fatal(err)
			}
			first := slices.Clone(driver.writes)
			if len(first) != len(plan.Routes)+len(plan.Rules) {
				t.Fatalf("unexpected write count: %d", len(first))
			}
			n := len(plan.Rules)
			for i, write := range first {
				if !write.add || i < n && write.obj.route.Kind != UnreachableRoute ||
					i >= n && i < 2*n && (write.obj.route.Kind != TunnelRoute || write.obj.oif != 92) ||
					i >= 2*n && !write.obj.rule {
					t.Fatalf("unexpected preparation order at %d: %+v", i, write)
				}
			}
			if err := backend.CheckOwnedRoutes(ctx, plan, 92); err != nil {
				t.Fatal(err)
			}
			if err := backend.PrepareOwnedRoutes(ctx, plan, 92); err != nil || !slices.Equal(first, driver.writes) {
				t.Fatalf("replay wrote state: %v", err)
			}
			if err := backend.RemoveOwnedRoutes(ctx, plan, 92); err != nil {
				t.Fatal(err)
			}
			for i, write := range driver.writes[len(first):] {
				if write.add || write.obj != first[len(first)-1-i].obj {
					t.Fatalf("unsafe deletion order at %d", i)
				}
			}
			want := map[rpdbObject]struct{}{main: {}}
			if !maps.Equal(driver.objects, want) {
				t.Fatal("cleanup changed unrelated state")
			}
			if err := backend.RemoveOwnedRoutes(ctx, plan, 92); err != nil || len(driver.writes) != 2*len(first) {
				t.Fatalf("second remove mutated state: %v", err)
			}
		})
	}
}

func TestRPDBRejectsForeignAndUnconfirmedOwnership(t *testing.T) {
	for _, kind := range []string{"identical-unowned", "foreign-table-route", "foreign-priority", "foreign-table-rule"} {
		t.Run(kind, func(t *testing.T) {
			backend, driver, plan := rpdbFixture(t, EntrySide)
			table, priority := plan.Rules[0].Table, plan.Rules[0].Priority
			var foreign rpdbObject
			switch kind {
			case "identical-unowned":
				foreign = routeRPDBObject(plan.Routes[0], 92)
			case "foreign-table-route":
				foreign = routeRPDBObject(Route{Kind: TunnelRoute, Table: table, Destination: defaultIPv4, Metric: 110}, 4)
			case "foreign-priority":
				foreign = ruleRPDBObject(Rule{Table: 539, Priority: priority}, "test-other")
			case "foreign-table-rule":
				foreign = ruleRPDBObject(Rule{Table: table, Priority: priority + 100}, "test-other")
			}
			driver.objects[foreign] = struct{}{}
			if err := backend.PrepareOwnedRoutes(t.Context(), plan, 92); !errors.Is(err, ErrNativeGREConflict) {
				t.Fatalf("foreign state accepted at prepare: %v", err)
			}
			if err := backend.RemoveOwnedRoutes(t.Context(), plan, 92); !errors.Is(err, ErrNativeGREConflict) || len(driver.writes) != 0 {
				t.Fatalf("unowned state changed: %v", err)
			}
		})
	}
	t.Run("wrong-slot", func(t *testing.T) {
		backend, driver, plan := rpdbFixture(t, EntrySide)
		if err := backend.PrepareOwnedRoutes(t.Context(), plan, 92); err != nil {
			t.Fatal(err)
		}
		newPlan := plan
		newPlan.Owner.LinkID = testID(97)
		newPlan.Tunnel.Name = tunnelName(newPlan.Owner.LinkID)
		writes := len(driver.writes)
		if err := backend.RemoveOwnedRoutes(t.Context(), newPlan, 92); !errors.Is(err, ErrNativeGREConflict) || len(driver.writes) != writes {
			t.Fatalf("other slot changed reserved allocation: %v", err)
		}
	})
	t.Run("authority-denied", func(t *testing.T) {
		backend, driver, plan := rpdbFixture(t, EntrySide)
		driver.denied = true
		if err := backend.PrepareOwnedRoutes(t.Context(), plan, 92); !errors.Is(err, ErrNativeGREUnready) || len(driver.writes) != 0 {
			t.Fatalf("write without authority: %v", err)
		}
	})
	t.Run("wrong-tunnel", func(t *testing.T) {
		backend, driver, plan := rpdbFixture(t, ExitSide)
		driver.badTunnel = true
		if err := backend.PrepareOwnedRoutes(t.Context(), plan, 92); !errors.Is(err, ErrNativeGREConflict) || len(driver.writes) != 0 {
			t.Fatalf("write with an unverified tunnel: %v", err)
		}
	})
}

func TestRPDBPartialAndAmbiguousMutations(t *testing.T) {
	t.Run("known-partial-can-only-be-removed", func(t *testing.T) {
		backend, driver, plan := rpdbFixture(t, EntrySide)
		driver.failAt = 3
		if err := backend.PrepareOwnedRoutes(t.Context(), plan, 92); !errors.Is(err, errRPDBFixture) || len(driver.objects) != 2 {
			t.Fatalf("partial fixture failed: %v", err)
		}
		if err := backend.CheckOwnedRoutes(t.Context(), plan, 92); !errors.Is(err, ErrNativeGREConflict) {
			t.Fatalf("partial state passed Check: %v", err)
		}
		if err := backend.PrepareOwnedRoutes(t.Context(), plan, 92); !errors.Is(err, ErrNativeGREConflict) || len(driver.writes) != 3 {
			t.Fatalf("replayed partial mutation: %v", err)
		}
		if err := backend.RemoveOwnedRoutes(t.Context(), plan, 92); err != nil || len(driver.objects) != 0 {
			t.Fatalf("could not clean the acknowledged subset: %v", err)
		}
	})
	t.Run("create-ack-lost", func(t *testing.T) {
		backend, driver, plan := rpdbFixture(t, ExitSide)
		driver.failAt, driver.loseACK = 3, true
		if err := backend.PrepareOwnedRoutes(t.Context(), plan, 92); !errors.Is(err, errRPDBFixture) {
			t.Fatalf("ambiguous create succeeded: %v", err)
		}
		if err := backend.RemoveOwnedRoutes(t.Context(), plan, 92); !errors.Is(err, ErrNativeGREConflict) || len(driver.writes) != 3 {
			t.Fatalf("attempted cleanup after an ambiguous write: %v", err)
		}
	})
	t.Run("delete-ack-lost", func(t *testing.T) {
		backend, driver, plan := rpdbFixture(t, ExitSide)
		if err := backend.PrepareOwnedRoutes(t.Context(), plan, 92); err != nil {
			t.Fatal(err)
		}
		driver.failAt, driver.loseACK = len(driver.writes)+1, true
		if err := backend.RemoveOwnedRoutes(t.Context(), plan, 92); !errors.Is(err, errRPDBFixture) {
			t.Fatalf("ambiguous delete did not report its error: %v", err)
		}
		if err := backend.RemoveOwnedRoutes(t.Context(), plan, 92); err != nil || len(driver.objects) != 0 {
			t.Fatalf("read-confirmed delete could not resume: %v", err)
		}
	})
	t.Run("foreign-replaced-installed-route", func(t *testing.T) {
		backend, driver, plan := rpdbFixture(t, EntrySide)
		if err := backend.PrepareOwnedRoutes(t.Context(), plan, 92); err != nil {
			t.Fatal(err)
		}
		object := routeRPDBObject(plan.Routes[0], 92)
		delete(driver.objects, object)
		object.oif++
		driver.objects[object] = struct{}{}
		writes := len(driver.writes)
		if err := backend.RemoveOwnedRoutes(t.Context(), plan, 92); !errors.Is(err, ErrNativeGREConflict) || len(driver.writes) != writes {
			t.Fatalf("changed projection was deleted: %v", err)
		}
	})
}

func TestRPDBValidatePlanAndEncodeKernelProjection(t *testing.T) {
	for _, side := range []Side{EntrySide, ExitSide} {
		_, driver, plan := rpdbFixture(t, side)
		scope, err := validateRPDBPlan(plan, 92)
		if err != nil {
			t.Fatal(err)
		}
		objects, err := projectRPDB(t.Context(), driver, plan, 92)
		if err != nil {
			t.Fatal(err)
		}
		for _, object := range objects {
			body := encodeRPDBObject(object)
			decoded, relevant, err := decodeRPDBRow(body, syscall.AF_INET, object.rule, scope)
			if err != nil || !relevant || decoded != object {
				t.Fatalf("rtnetlink projection changed on read-back: %v", err)
			}
			if !object.rule && object.route.Kind == TunnelRoute &&
				binary.NativeEndian.Uint32(body[8:]) != syscall.RTNH_F_ONLINK {
				t.Fatal("kernel route lacks ONLINK for noprefixroute inner /31")
			}
			if object.rule && object.match.From.Bits() == 32 && side == EntrySide && object.iif != "lo" {
				t.Fatal("local source rule lacks the local-only lo selector")
			}
			_, flags := rpdbMutation(object, true)
			if flags != syscall.NLM_F_ACK|syscall.NLM_F_EXCL|syscall.NLM_F_CREATE {
				t.Fatal("creation may replace another object")
			}
		}
	}
	for _, kind := range []string{"main-table", "without-terminal", "wrong-gateway", "no-ingress", "terminal-overrules-route"} {
		t.Run(kind, func(t *testing.T) {
			backend, driver, plan := rpdbFixture(t, EntrySide)
			switch kind {
			case "main-table":
				plan.Rules[0].Table = 254
			case "without-terminal":
				plan.Routes = plan.Routes[:len(plan.Routes)-1]
			case "wrong-gateway":
				plan.Routes[0].Via = netip.MustParseAddr("192.0.2.99")
			case "no-ingress":
				plan.Rules[0].Ingress = SelectorOrigin{}
			case "terminal-overrules-route":
				plan.Routes[1].Metric = 1
			}
			if err := backend.PrepareOwnedRoutes(t.Context(), plan, 92); !errors.Is(err, ErrNativeGREInvalid) || len(driver.writes) != 0 {
				t.Fatalf("unsafe plan mutated kernel: %v", err)
			}
		})
	}
}

func TestRPDBWireRejectsForeignRouteAndRuleFeatures(t *testing.T) {
	_, _, plan := rpdbFixture(t, ExitSide)
	scope, err := validateRPDBPlan(plan, 92)
	if err != nil {
		t.Fatal(err)
	}
	route := encodeRPDBObject(routeRPDBObject(plan.Routes[0], 92))
	rule := encodeRPDBObject(ruleRPDBObject(plan.Rules[0], "test-egress"))
	cases := []struct {
		name string
		body []byte
		rule bool
		edit func([]byte) []byte
	}{
		{"route proto", route, false, func(b []byte) []byte { b[5] = 4; return b }},
		{"route without onlink", route, false, func(b []byte) []byte { binary.NativeEndian.PutUint32(b[8:], 0); return b }},
		{"route multipath", route, false, func(b []byte) []byte { return putGREAttr(b, syscall.RTA_MULTIPATH, []byte{1}) }},
		{"rule goto", rule, true, func(b []byte) []byte { b[7] = 2; return b }},
		{"rule fwmark", rule, true, func(b []byte) []byte { return rpdbU32(b, 10, 1) }},
		{"rule suppress", rule, true, func(b []byte) []byte { return rpdbU32(b, rpdbFRASuppressLen, 0) }},
		{"duplicate table", rule, true, func(b []byte) []byte { return rpdbU32(b, rpdbFRATable, 338) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := decodeRPDBRow(tc.edit(slices.Clone(tc.body)), syscall.AF_INET, tc.rule, scope); !errors.Is(err, ErrNativeGREConflict) {
				t.Fatalf("foreign route/rule form accepted: %v", err)
			}
		})
	}
	for _, tc := range []struct {
		data []byte
		rule bool
	}{{route, false}, {rule, true}} {
		object := slices.Clone(tc.data)
		object[0] = syscall.AF_INET6
		// A valid table/priority key in IPv6 is still a collision.
		if _, _, err := decodeRPDBRow(object, syscall.AF_INET6, tc.rule, scope); !errors.Is(err, ErrNativeGREConflict) {
			t.Fatalf("cross-family allocation was accepted: %v", err)
		}
	}
}

func TestRPDBIngressAcceptsLocalVethWithPeerNamespace(t *testing.T) {
	link := greLinkSnapshot{index: 11, hardware: syscall.ARPHRD_ETHER, attrs: map[uint16][]byte{
		syscall.IFLA_IFNAME: nlText("pairwan"),
		iflaLinkNetNSID:     nlU32(0),
	}}
	if got, err := rpdbIngressName(link, SelectorOrigin{Interface: 11}); err != nil || got != "pairwan" {
		t.Fatalf("local veth uplink was rejected: %q, %v", got, err)
	}
	if _, err := rpdbIngressName(link, SelectorOrigin{Interface: 12}); !errors.Is(err, ErrNativeGREConflict) {
		t.Fatalf("wrong local ifindex was accepted: %v", err)
	}
	loopback := greLinkSnapshot{index: 1, hardware: syscall.ARPHRD_LOOPBACK, flags: syscall.IFF_LOOPBACK,
		attrs: map[uint16][]byte{syscall.IFLA_IFNAME: nlText("lo")}}
	if got, err := rpdbIngressName(loopback, SelectorOrigin{Local: true}); err != nil || got != "lo" {
		t.Fatalf("local-output selector rejected: %q, %v", got, err)
	}
	if _, err := rpdbIngressName(loopback, SelectorOrigin{Interface: 1}); !errors.Is(err, ErrNativeGREConflict) {
		t.Fatalf("loopback accepted as a forwarded ingress: %v", err)
	}
	link.attrs[syscall.IFLA_IFNAME] = nlText("bad name")
	if _, err := rpdbIngressName(link, SelectorOrigin{Interface: 11}); !errors.Is(err, ErrNativeGREConflict) {
		t.Fatalf("invalid interface name accepted: %v", err)
	}
}

func TestRPDBReconcilesExpiredDeleteUnderNewAuthority(t *testing.T) {
	for _, applied := range []bool{false, true} {
		t.Run(fmt.Sprint(applied), func(t *testing.T) {
			backend, driver, plan := rpdbFixture(t, ExitSide)
			if err := backend.PrepareOwnedRoutes(t.Context(), plan, 92); err != nil {
				t.Fatal(err)
			}
			readCalls := driver.readCalls
			driver.failAt = len(driver.writes) + 1
			driver.loseACK, driver.expireOnWrite = applied, true
			expiring, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			err := backend.RemoveOwnedRoutes(expiring, plan, 92)
			cancel()
			if !errors.Is(err, context.DeadlineExceeded) || len(driver.writes) != driver.failAt ||
				driver.readCalls != readCalls+1 {
				t.Fatalf("expired delete used the same context to reconcile: %v", err)
			}
			uncertain := driver.writes[driver.failAt-1].obj
			claim := backend.owned[plan.Owner.Slot]
			if claim.pendingDelete == nil || *claim.pendingDelete != uncertain {
				t.Fatal("failed delete did not record its exact target")
			}
			if err := backend.RemoveOwnedRoutes(t.Context(), plan, 92); err != nil || len(driver.objects) != 0 {
				t.Fatalf("new authority could not resume cleanup: %v", err)
			}
			if want := []RPDBAction{RPDBPrepare, RPDBRemove, RPDBRemove}; !slices.Equal(driver.authority, want) {
				t.Fatalf("cleanup did not acquire a fresh authority: %v", driver.authority)
			}
			repeats := 0
			for _, write := range driver.writes {
				if !write.add && write.obj == uncertain {
					repeats++
				}
			}
			if applied && repeats != 1 || !applied && repeats != 2 {
				t.Fatalf("incorrect handling of the ambiguous object: %d delete attempts", repeats)
			}
		})
	}
}

func TestRPDBPendingDeleteRejectsOtherInventoryChanges(t *testing.T) {
	backend, driver, plan := rpdbFixture(t, ExitSide)
	if err := backend.PrepareOwnedRoutes(t.Context(), plan, 92); err != nil {
		t.Fatal(err)
	}
	driver.failAt, driver.loseACK = len(driver.writes)+1, true
	if err := backend.RemoveOwnedRoutes(t.Context(), plan, 92); !errors.Is(err, errRPDBFixture) {
		t.Fatalf("lost ACK fixture failed: %v", err)
	}
	claim := backend.owned[plan.Owner.Slot]
	if claim.pendingDelete == nil {
		t.Fatal("lost ACK left no record")
	}
	pending := *claim.pendingDelete
	other := claim.projection[0]
	delete(driver.objects, other)
	writes := len(driver.writes)
	if err := backend.RemoveOwnedRoutes(t.Context(), plan, 92); !errors.Is(err, ErrNativeGREConflict) ||
		len(driver.writes) != writes || claim.pendingDelete == nil || *claim.pendingDelete != pending {
		t.Fatalf("a second missing object was treated as an acknowledged delete: %v", err)
	}
	driver.objects[other] = struct{}{}
	foreign := routeRPDBObject(Route{Table: other.route.Table, Kind: TunnelRoute, Destination: defaultIPv4, Metric: 1234}, 7)
	driver.objects[foreign] = struct{}{}
	if err := backend.RemoveOwnedRoutes(t.Context(), plan, 92); !errors.Is(err, ErrNativeGREConflict) ||
		len(driver.writes) != writes || claim.pendingDelete == nil || *claim.pendingDelete != pending {
		t.Fatalf("foreign insert was tolerated during reconciliation: %v", err)
	}
	delete(driver.objects, foreign)
	if err := backend.RemoveOwnedRoutes(t.Context(), plan, 92); err != nil {
		t.Fatalf("could not retry after clean inventory: %v", err)
	}
}

func TestRPDBRemoveUsesExactPlanAndSavedIngress(t *testing.T) {
	for _, renamed := range []bool{false, true} {
		t.Run(fmt.Sprint(renamed), func(t *testing.T) {
			backend, driver, plan := rpdbFixture(t, ExitSide)
			if err := backend.PrepareOwnedRoutes(t.Context(), plan, 92); err != nil {
				t.Fatal(err)
			}
			for _, write := range driver.writes {
				if write.obj.rule {
					driver.detachedIIF = write.obj.iif
					break
				}
			}
			if renamed {
				driver.ingressRename = "wanretired"
			} else {
				driver.ingressErr = syscall.ENODEV
			}
			lookups, writes := driver.ingressCalls, len(driver.writes)
			if err := backend.CheckOwnedRoutes(t.Context(), plan, 92); !errors.Is(err, ErrNativeGREConflict) {
				t.Fatalf("check accepted the detached rule: %v", err)
			}
			if err := backend.PrepareOwnedRoutes(t.Context(), plan, 92); !errors.Is(err, ErrNativeGREConflict) {
				t.Fatalf("prepare accepted the detached rule: %v", err)
			}
			altered := cloneRPDBPlan(plan)
			altered.Routes[0], altered.Routes[1] = altered.Routes[1], altered.Routes[0]
			if err := backend.RemoveOwnedRoutes(t.Context(), altered, 92); !errors.Is(err, ErrNativeGREConflict) ||
				len(driver.writes) != writes {
				t.Fatalf("remove accepted a plan different from the saved plan: %v", err)
			}
			if err := backend.RemoveOwnedRoutes(t.Context(), plan, 92); err != nil || len(driver.objects) != 0 ||
				driver.ingressCalls != lookups {
				t.Fatalf("cleanup re-resolved ingress or left objects: %v", err)
			}
		})
	}
}

func TestRPDBDetachedIngressFlagIsOnlyNormalizedForRemove(t *testing.T) {
	_, _, plan := rpdbFixture(t, ExitSide)
	scope, err := validateRPDBPlan(plan, 92)
	if err != nil {
		t.Fatal(err)
	}
	saved := ruleRPDBObject(plan.Rules[0], "pairwan")
	raw := encodeRPDBObject(saved)
	binary.NativeEndian.PutUint32(raw[8:], rpdbIIFDetached)
	if _, _, err := decodeRPDBRow(raw, syscall.AF_INET, true, scope); !errors.Is(err, ErrNativeGREConflict) {
		t.Fatalf("ordinary inventory accepted a detached rule: %v", err)
	}
	scope.allowDetachedIngress = true
	if observed, relevant, err := decodeRPDBRow(raw, syscall.AF_INET, true, scope); err != nil || !relevant || observed != saved {
		t.Fatalf("cleanup lost the old kernel rule identity: %+v, %v", observed, err)
	}
	binary.NativeEndian.PutUint32(raw[8:], rpdbIIFDetached|0x10)
	if _, _, err := decodeRPDBRow(raw, syscall.AF_INET, true, scope); !errors.Is(err, ErrNativeGREConflict) {
		t.Fatalf("cleanup accepted other rule state flags: %v", err)
	}
}
