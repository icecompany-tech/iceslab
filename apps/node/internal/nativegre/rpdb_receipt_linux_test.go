package nativegre

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestRPDBRouteReceiptCanonicalAndComplete(t *testing.T) {
	backend, kernel, plan := rpdbFixture(t, EntrySide)
	if raw, err := backend.RouteReceipt(plan); !errors.Is(err, ErrNativeGREConflict) || raw != "" {
		t.Fatalf("unexpected unacknowledged receipt: %v", err)
	}
	if err := backend.PrepareOwnedRoutes(t.Context(), plan, 92); err != nil {
		t.Fatal(err)
	}
	raw, err := backend.RouteReceipt(plan)
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := decodeRouteReceipt(plan, raw)
	if err != nil || got.Index != 92 || !slices.Equal(got.Ingress, []string{"test-6", "lo"}) {
		t.Fatalf("unexpected receipt: %+v, %v", got, err)
	}
	digest, err := routeProjectionDigest(plan)
	if err != nil || got.ProjectionSHA256 != digest {
		t.Fatal("receipt was not bound to the canonical projection")
	}
	for _, tc := range []struct{ name, raw string }{
		{"unknown field", strings.Replace(raw, "{", `{"unknown":true,`, 1)},
		{"duplicate index", strings.Replace(raw, `"index":92`, `"index":92,"index":92`, 1)},
		{"null index", strings.Replace(raw, `"index":92`, `"index":null`, 1)},
		{"underlay index", strings.Replace(raw, `"index":92`, `"index":5`, 1)},
		{"ingress index", strings.Replace(raw, `"index":92`, `"index":6`, 1)},
		{"overflow index", strings.Replace(raw, `"index":92`, `"index":2147483648`, 1)},
		{"noncanonical spacing", raw + " "},
		{"missing ingress", strings.Replace(raw, `,"ingress":["test-6","lo"]`, "", 1)},
		{"null ingress", strings.Replace(raw, `["test-6","lo"]`, "null", 1)},
		{"wrong local IIF", strings.Replace(raw, `"lo"`, `"other"`, 1)},
		{"physical IIF as loopback", strings.Replace(raw, `"test-6"`, `"lo"`, 1)},
		{"invalid IIF", strings.Replace(raw, `"test-6"`, `"a/b"`, 1)},
		{"wrong projection digest", strings.Replace(raw, digest, strings.Repeat("a", 64), 1)},
		{"oversize", strings.Repeat(" ", maxRouteReceiptBytes+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.raw == raw || validateRouteReceipt(plan, tc.raw) == nil {
				t.Fatal("invalid receipt accepted")
			}
		})
	}
	changed := cloneRPDBPlan(plan)
	changed.Rules[0].Ingress.Interface++
	if err := validateRouteReceipt(changed, raw); !errors.Is(err, ErrNativeGREConflict) {
		t.Fatalf("receipt accepted a different valid projection: %v", err)
	}
	claim := backend.owned[plan.Owner.Slot]
	delete(claim.acked, claim.projection[0])
	if partial, err := backend.RouteReceipt(plan); !errors.Is(err, ErrNativeGREConflict) || partial != "" {
		t.Fatalf("incomplete ACK set produced a receipt: %v", err)
	}
	if len(kernel.writes) != len(plan.Rules)+len(plan.Routes) {
		t.Fatal("reading or validating a receipt wrote to the kernel")
	}
}

func TestRPDBRemoveWithReceiptReconcilesLiveLostACK(t *testing.T) {
	ctx := t.Context()
	backend, kernel, plan, raw := preparedRPDBRouteReceipt(t)
	receipt, _, err := decodeRouteReceipt(plan, raw)
	if err != nil {
		t.Fatal(err)
	}
	receipt.Index++
	forged, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	writes := len(kernel.writes)
	if err := backend.RemoveWithReceipt(ctx, plan, string(forged)); !errors.Is(err, ErrNativeGREConflict) || len(kernel.writes) != writes {
		t.Fatalf("different receipt index reached cleanup: %v", err)
	}

	kernel.failAt, kernel.loseACK = writes+1, true
	if err := backend.RemoveWithReceipt(ctx, plan, raw); !errors.Is(err, errRPDBFixture) {
		t.Fatalf("expected lost ACK: %v", err)
	}
	claim := backend.owned[plan.Owner.Slot]
	if claim == nil || claim.pendingDelete == nil {
		t.Fatal("live claim lost its pending deletion")
	}
	if after, err := backend.RouteReceipt(plan); !errors.Is(err, ErrNativeGREConflict) || after != "" {
		t.Fatalf("uncertain live claim minted a new receipt: %v", err)
	}
	if err := backend.RemoveWithReceipt(ctx, plan, raw); err != nil ||
		len(kernel.objects) != 0 || len(backend.owned) != 0 ||
		!slices.Equal(kernel.authority, []RPDBAction{RPDBPrepare, RPDBRemove, RPDBRemove}) {
		t.Fatalf("live removal did not reconcile against its original receipt: %v", err)
	}
}

func TestRPDBRemoveWithReceiptRequiresRecoveryOptIn(t *testing.T) {
	ctx := t.Context()
	old, kernel, plan, raw := preparedRPDBRouteReceipt(t)
	local := old.local
	local.Generation = testID(68)
	// This legacy-style callback grants a lease for any action. The receipt
	// must never route cold recovery through it as a new action value.
	actions := []RPDBAction{}
	authority := func(_ context.Context, _ Endpoint, _ JournalIdentity, _ NetlinkPlan, index int, action RPDBAction) (func(), error) {
		actions = append(actions, action)
		if action != RPDBCheckAbsent || index != 0 {
			t.Fatal("standard authority received a cold removal request")
		}
		kernel.held = true
		return func() { kernel.held = false }, nil
	}
	if b, err := NewRecoverableLinuxRPDB(local, old.id, authority, nil); b != nil || !errors.Is(err, ErrNativeGREInvalid) {
		t.Fatal("missing explicit recovery authority was accepted")
	}
	backend, err := NewLinuxRPDB(local, old.id, authority)
	if err != nil {
		t.Fatal(err)
	}
	backend.open = old.open
	kernel.badTunnel = true
	writes, objects := len(kernel.writes), len(kernel.objects)
	if err := backend.RemoveWithReceipt(ctx, plan, raw); !errors.Is(err, ErrNativeGREConflict) ||
		len(kernel.writes) != writes || len(kernel.objects) != objects || len(backend.owned) != 0 {
		t.Fatalf("receipt enabled recovery without opt-in: %v", err)
	}
	clear(kernel.objects)
	if err := backend.RemoveWithReceipt(ctx, plan, raw); err != nil || len(kernel.writes) != writes ||
		!slices.Equal(actions, []RPDBAction{RPDBCheckAbsent, RPDBCheckAbsent}) {
		t.Fatalf("standard backend did not prove empty scope: %v", err)
	}
}

func TestRPDBRemoveWithReceiptRecoversOnlyExactScope(t *testing.T) {
	for _, tc := range []struct {
		name      string
		alter     func(*rpdbFake, NetlinkPlan)
		denied    bool
		nilLease  bool
		inFlight  bool
		want      error
		wantWrite bool
	}{
		{name: "exact set", wantWrite: true},
		{name: "exact detached ingress", wantWrite: true, alter: func(k *rpdbFake, _ NetlinkPlan) {
			k.detachedIIF = "test-8"
		}},
		{name: "hole in the prefix", want: ErrNativeGREConflict, alter: func(k *rpdbFake, p NetlinkPlan) {
			delete(k.objects, routeRPDBObject(p.Routes[1], 92))
		}},
		{name: "changed route in the prefix", want: ErrNativeGREConflict, alter: func(k *rpdbFake, p NetlinkPlan) {
			route := p.Routes[0]
			delete(k.objects, routeRPDBObject(route, 92))
			route.Metric++
			k.objects[routeRPDBObject(route, 92)] = struct{}{}
		}},
		{name: "changed detached ingress", want: ErrNativeGREConflict, alter: func(k *rpdbFake, p NetlinkPlan) {
			rule := p.Rules[0]
			delete(k.objects, ruleRPDBObject(rule, "test-8"))
			k.detachedIIF = "renamed"
			k.objects[ruleRPDBObject(rule, k.detachedIIF)] = struct{}{}
		}},
		{name: "empty set", alter: func(k *rpdbFake, _ NetlinkPlan) {
			clear(k.objects)
			k.badTunnel = true
		}},
		{name: "scope contains a foreign rule", want: ErrNativeGREConflict, alter: func(k *rpdbFake, p NetlinkPlan) {
			rule := p.Rules[0]
			rule.Table = 5000
			k.objects[ruleRPDBObject(rule, "foreign")] = struct{}{}
		}},
		{name: "tunnel ownership changed", want: ErrNativeGREConflict, alter: func(k *rpdbFake, _ NetlinkPlan) { k.badTunnel = true }},
		{name: "authority denies", denied: true, want: ErrNativeGREUnready},
		{name: "missing authority lease", nilLease: true, want: ErrNativeGREUnready},
		{name: "receipt appears during authority", inFlight: true, want: ErrNativeGREConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, kernel, plan, raw := preparedRPDBRouteReceipt(t)
			if tc.alter != nil {
				tc.alter(kernel, plan)
			}
			unrelated := routeRPDBObject(Route{Table: 254, Kind: TunnelRoute, Destination: defaultIPv4}, 4)
			kernel.objects[unrelated] = struct{}{}
			kernel.ingressErr = errRPDBFixture // Recovery uses the recorded IIF names.
			var backend *LinuxRPDB
			recoveryCalls := 0
			backend = rebootRPDBWithReceipt(t, old, func(_ context.Context, local Endpoint, id JournalIdentity, candidate NetlinkPlan, index int, receipt string) (func(), error) {
				recoveryCalls++
				if local.Generation == plan.Owner.Generation || id != old.id || index != 92 || receipt != raw ||
					!reflect.DeepEqual(candidate, plan) || kernel.held {
					t.Fatal("recovery authority received the wrong proof or scope")
				}
				if !backend.mu.TryLock() {
					t.Fatal("backend held mutex across recovery authority")
				}
				if tc.inFlight {
					backend.owned[plan.Owner.Slot] = old.owned[plan.Owner.Slot]
				}
				backend.mu.Unlock()
				if tc.denied {
					return nil, ErrNativeGREUnready
				}
				if tc.nilLease {
					return nil, nil
				}
				kernel.held = true
				return func() { kernel.held = false }, nil
			})
			if tc.denied || tc.nilLease {
				backend.authority = func(_ context.Context, _ Endpoint, _ JournalIdentity, _ NetlinkPlan, idx int, action RPDBAction) (func(), error) {
					if action != RPDBCheckAbsent || idx != 0 || kernel.held {
						t.Fatal("refusal triggered a mutation")
					}
					kernel.held = true
					return func() { kernel.held = false }, nil
				}
			}
			writes, lookups := len(kernel.writes), kernel.ingressCalls
			err := backend.RemoveWithReceipt(t.Context(), plan, raw)
			if !errors.Is(err, tc.want) || recoveryCalls != 1 || kernel.held || kernel.ingressCalls != lookups {
				t.Fatalf("unexpected recovery: %v", err)
			}
			if tc.wantWrite {
				projection := slices.Clone(old.owned[plan.Owner.Slot].projection)
				slices.Reverse(projection)
				for i, obj := range projection {
					if writes+i >= len(kernel.writes) || kernel.writes[writes+i] != (rpdbWrite{obj: obj}) {
						t.Fatal("recovery did not remove exactly the confirmed projection in reverse order")
					}
				}
				if len(kernel.writes)-writes != len(projection) || len(kernel.objects) != 1 {
					t.Fatal("recovery wrote beyond the confirmed projection")
				}
			} else if len(kernel.writes) != writes {
				t.Fatal("failed or empty recovery wrote to the kernel")
			}
			if _, ok := kernel.objects[unrelated]; !ok || !tc.inFlight && len(backend.owned) != 0 {
				t.Fatal("recovery removed unrelated state or created a local claim")
			}
		})
	}
}

func TestRPDBRemoveWithReceiptResumesPartialColdDelete(t *testing.T) {
	for _, loseACK := range []bool{false, true} {
		name := "failed delete"
		if loseACK {
			name = "lost delete ACK"
		}
		t.Run(name, func(t *testing.T) {
			old, kernel, plan, raw := preparedRPDBRouteReceipt(t)
			projection := old.owned[plan.Owner.Slot].projection
			authority := func(context.Context, Endpoint, JournalIdentity, NetlinkPlan, int, string) (func(), error) {
				kernel.held = true
				return func() { kernel.held = false }, nil
			}
			first := rebootRPDBWithReceipt(t, old, authority)
			writes := len(kernel.writes)
			kernel.failAt, kernel.loseACK = writes+2, loseACK
			if err := first.RemoveWithReceipt(t.Context(), plan, raw); !errors.Is(err, errRPDBFixture) ||
				len(kernel.writes) != writes+2 || len(first.owned) != 0 {
				t.Fatalf("expected failed partial cleanup without adopting remaining rows: %v", err)
			}
			prefix := len(projection) - 1
			if loseACK {
				prefix--
			}
			if len(kernel.objects) != prefix {
				t.Fatal("wrong remaining prefix after interrupted deletion")
			}
			second := rebootRPDBWithReceipt(t, old, authority)
			if err := second.RemoveWithReceipt(t.Context(), plan, raw); err != nil ||
				len(kernel.objects) != 0 || len(second.owned) != 0 {
				t.Fatalf("cold recovery did not resume the exact prefix: %v", err)
			}
			assertRPDBDeletedPrefix(t, kernel.writes[writes+2:], projection[:prefix])
		})
	}
}

func TestRPDBRemoveWithIntentNeedsDistinctColdAuthority(t *testing.T) {
	ctx := t.Context()
	old, kernel, plan := rpdbFixture(t, ExitSide)
	raw, projection := testRPDBWriteAheadIntent(t, plan)
	// The first rule is installed, but its ACK is lost before Prepared.
	kernel.failAt, kernel.loseACK = len(plan.Routes)+1, true
	if err := old.PrepareOwnedRoutes(ctx, plan, 92); !errors.Is(err, errRPDBFixture) || len(kernel.objects) != kernel.failAt {
		t.Fatalf("fixture did not stop after a partial prepare: %v", err)
	}
	if receipt, err := old.RouteReceipt(plan); receipt != "" || !errors.Is(err, ErrNativeGREConflict) {
		t.Fatalf("partial prepare unexpectedly minted an ACK receipt: %v", err)
	}
	writes := len(kernel.writes)
	ackCalls := 0
	ackAuthority := func(context.Context, Endpoint, JournalIdentity, NetlinkPlan, int, string) (func(), error) {
		ackCalls++
		return nil, ErrNativeGREUnready
	}
	local := old.local
	local.Generation = testID(67)
	absenceCalls := 0
	absenceAuthority := func(_ context.Context, current Endpoint, id JournalIdentity, candidate NetlinkPlan, index int, action RPDBAction) (func(), error) {
		if current != local || id != old.id || !reflect.DeepEqual(candidate, plan) ||
			index != 0 || action != RPDBCheckAbsent || kernel.held {
			t.Fatal("intent fallback did not request a read-only absence check with index zero")
		}
		absenceCalls++
		kernel.held = true
		return func() { kernel.held = false }, nil
	}
	rebooted, err := NewRecoverableLinuxRPDB(local, old.id, absenceAuthority, ackAuthority)
	if err != nil {
		t.Fatal(err)
	}
	rebooted.open = old.open
	reads := kernel.readCalls
	if err := rebooted.RemoveWithIntent(ctx, plan, raw); !errors.Is(err, ErrNativeGREConflict) ||
		ackCalls != 0 || len(kernel.writes) != writes || len(kernel.objects) != writes || len(rebooted.owned) != 0 {
		t.Fatalf("intent without authority did not reject occupied scope: %v", err)
	}
	occupied := kernel.objects
	kernel.objects = make(map[rpdbObject]struct{})
	if err := rebooted.RemoveWithIntent(ctx, plan, raw); err != nil ||
		absenceCalls != 2 || kernel.readCalls-reads != 2 || ackCalls != 0 ||
		len(kernel.writes) != writes || len(kernel.objects) != 0 || len(rebooted.owned) != 0 || kernel.held {
		t.Fatalf("intent without authority did not prove empty scope: %v", err)
	}
	kernel.objects = occupied

	intentCalls := 0
	intentAuthority := func(_ context.Context, local Endpoint, id JournalIdentity, candidate NetlinkPlan, index int, intent string) (func(), error) {
		intentCalls++
		if local != rebooted.local || id != old.id || !reflect.DeepEqual(candidate, plan) || index != 92 || intent != raw {
			t.Fatal("intent authority received a different scope or proof")
		}
		kernel.held = true
		return func() { kernel.held = false }, nil
	}
	if b, err := NewIntentRecoverableLinuxRPDB(rebooted.local, old.id, rebooted.authority, ackAuthority, nil); b != nil || !errors.Is(err, ErrNativeGREInvalid) {
		t.Fatal("intent constructor accepted a missing authority")
	}
	backend, err := NewIntentRecoverableLinuxRPDB(rebooted.local, old.id, rebooted.authority, ackAuthority, intentAuthority)
	if err != nil {
		t.Fatal(err)
	}
	backend.open = old.open
	if err := backend.RemoveWithReceipt(ctx, plan, raw); !errors.Is(err, ErrNativeGREUnready) ||
		intentCalls != 0 || ackCalls != 1 || len(kernel.writes) != writes {
		t.Fatalf("receipt cleanup used intent permission: %v", err)
	}
	if err := backend.RemoveWithIntent(ctx, plan, raw); err != nil || intentCalls != 1 || ackCalls != 1 ||
		len(kernel.objects) != 0 || len(backend.owned) != 0 {
		t.Fatalf("intent cleanup did not remove precisely the installed prefix: %v", err)
	}
	assertRPDBDeletedPrefix(t, kernel.writes[writes:], projection[:writes])
}

func TestRPDBRemoveWithIntentUsesLivePartialClaim(t *testing.T) {
	ctx := t.Context()
	backend, kernel, plan := rpdbFixture(t, ExitSide)
	raw, projection := testRPDBWriteAheadIntent(t, plan)
	// The attempted next write fails without adding its row.
	kernel.failAt = len(plan.Routes) + 1
	if err := backend.PrepareOwnedRoutes(ctx, plan, 92); !errors.Is(err, errRPDBFixture) || len(kernel.objects) != kernel.failAt-1 {
		t.Fatalf("fixture did not retain the partial acknowledgements: %v", err)
	}
	writes, prefix := len(kernel.writes), len(kernel.objects)
	if err := backend.RemoveWithIntent(ctx, plan, raw); err != nil ||
		len(kernel.objects) != 0 || len(backend.owned) != 0 ||
		!slices.Equal(kernel.authority, []RPDBAction{RPDBPrepare, RPDBRemove}) {
		t.Fatalf("live partial claim did not use ordinary removal: %v", err)
	}
	assertRPDBDeletedPrefix(t, kernel.writes[writes:], projection[:prefix])
}

func testRPDBWriteAheadIntent(t *testing.T, plan NetlinkPlan) (string, []rpdbObject) {
	t.Helper()
	digest, err := routeProjectionDigest(plan)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(plan.Rules))
	for i := range names {
		names[i] = "test-8"
	}
	intent := routeReceipt{Index: 92, Ingress: names, ProjectionSHA256: digest}
	body, err := json.Marshal(intent)
	if err != nil {
		t.Fatal(err)
	}
	return string(body), intent.objects(plan)
}

func assertRPDBDeletedPrefix(t *testing.T, writes []rpdbWrite, prefix []rpdbObject) {
	t.Helper()
	if len(writes) != len(prefix) {
		t.Fatalf("deletes = %d, want %d", len(writes), len(prefix))
	}
	for i, row := range writes {
		if row != (rpdbWrite{obj: prefix[len(prefix)-1-i]}) {
			t.Fatalf("delete %d did not follow the exact reverse projection order", i)
		}
	}
}

func preparedRPDBRouteReceipt(t *testing.T) (*LinuxRPDB, *rpdbFake, NetlinkPlan, string) {
	t.Helper()
	backend, kernel, plan := rpdbFixture(t, ExitSide)
	if err := backend.PrepareOwnedRoutes(t.Context(), plan, 92); err != nil {
		t.Fatal(err)
	}
	raw, err := backend.RouteReceipt(plan)
	if err != nil {
		t.Fatal(err)
	}
	return backend, kernel, plan, raw
}

func rebootRPDBWithReceipt(t *testing.T, old *LinuxRPDB, recovery RPDBRecoveryAuthority) *LinuxRPDB {
	t.Helper()
	local := old.local
	local.Generation = testID(67)
	backend, err := NewRecoverableLinuxRPDB(local, old.id, func(context.Context, Endpoint, JournalIdentity, NetlinkPlan, int, RPDBAction) (func(), error) {
		t.Fatal("cold recovery used normal RPDB authority")
		return nil, ErrNativeGREUnready
	}, recovery)
	if err != nil {
		t.Fatal(err)
	}
	backend.open = old.open
	return backend
}
