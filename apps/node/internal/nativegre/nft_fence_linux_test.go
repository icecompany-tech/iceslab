package nativegre

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type nftFakeTable struct {
	cap    nftCapsule
	handle uint64
	marker string
	lease  bool
	tamper bool
}

type nftFake struct {
	tables map[string]nftFakeTable
	target string
	next   nftFakeTable
	writes []string
	fail   error
}

func nftJSON(rows []map[string]any) ([]byte, error) {
	if rows == nil {
		rows = []map[string]any{}
	}
	return json.Marshal(map[string]any{"nftables": rows})
}

func (d *nftFake) Tables(context.Context) ([]byte, error) {
	var rows []map[string]any
	for name, table := range d.tables {
		rows = append(rows, map[string]any{"table": nftTable{Name: name, Family: "inet", Handle: table.handle}})
	}
	return nftJSON(rows)
}

func (d *nftFake) Table(_ context.Context, name string) ([]byte, error) {
	table, ok := d.tables[name]
	if !ok {
		return nil, errFixtureFailure
	}
	cap := table.cap
	rows := []map[string]any{{"table": nftTable{Name: name, Family: "inet", Handle: table.handle, Comment: table.marker}}}
	encoded, err := encodeNFTCapsule(cap)
	if err != nil {
		return nil, err
	}
	for i := 0; len(encoded) > 0; i++ {
		size := min(nftChunkLen, len(encoded))
		rows = append(rows, map[string]any{"chain": nftChain{Family: "inet", Table: name, Name: nftChunkName(i), Comment: encoded[:size]}})
		encoded = encoded[size:]
	}
	for _, hook := range nftHooks(cap.Plan.Side) {
		rows = append(rows, map[string]any{"chain": nftChain{Family: "inet", Table: name, Name: hook.name, Type: hook.kind,
			Hook: hook.hook, Priority: hook.priority, Policy: "accept"}})
	}
	for i, rule := range nftFenceRules(cap.Plan, cap.Cutoff) {
		var exprs []nftExpr
		for _, part := range rule.terms {
			exprs = append(exprs, part.expr)
		}
		if i == 0 && table.tamper {
			exprs[0] = nftExpr{"accept": nil}
		}
		rows = append(rows, map[string]any{"rule": nftRuleRow{Family: "inet", Table: name, Chain: rule.chain, Comment: nftRuleTag(i), Expr: exprs}})
	}
	if cap.State == nftOpened {
		set := map[string]any{"family": "inet", "table": name, "name": "lease", "type": "iface_index", "flags": []string{"timeout"}}
		if table.lease {
			set["elem"] = []any{map[string]any{"elem": map[string]any{"val": strconv.Itoa(cap.IfIndex), "timeout": 8, "expires": 4}}}
		}
		rows = append(rows, map[string]any{"set": set})
	}
	return nftJSON(rows)
}

func (d *nftFake) Apply(_ context.Context, input []byte) error {
	d.writes = append(d.writes, string(input))
	if d.fail != nil {
		return d.fail
	}
	d.tables[d.target] = d.next
	return nil
}

func (d *nftFake) InterfaceIndex(_ context.Context, name string) (int, error) {
	if strings.HasPrefix(name, "ng") {
		return 12, nil
	}
	return strconv.Atoi(name)
}

func nftFixture(t *testing.T, side Side) (*LinuxNFTFence, *nftFake, FencePlan, *time.Time) {
	t.Helper()
	f := testFixture()
	local, peer := f.entry, f.exit
	if side == ExitSide {
		local, peer = peer, local
	}
	drawing, err := Compile(f.plan, f.pair, local, peer.Claims, f.now)
	if err != nil {
		t.Fatal(err)
	}
	id := JournalIdentity{StoreID: testID(51), NodeID: local.Claims.NodeID, Namespace: local.Namespace}
	endpoint := Endpoint{Namespace: id.Namespace, NodeID: id.NodeID, Generation: local.Generation}
	driver := &nftFake{tables: make(map[string]nftFakeTable)}
	backend, err := NewLinuxNFTFence(endpoint, id, driver, func(_ context.Context, owner Owner, _ Tunnel) (int, error) {
		if owner != drawing.Fence.Owner {
			return 0, ErrNativeGREConflict
		}
		return 12, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	backend.now = func() time.Time { return f.now }
	driver.target = backend.tableName(f.plan.LinkID)
	return backend, driver, drawing.Fence, &f.now
}

func TestNFTFenceLifecycleAndRecovery(t *testing.T) {
	for _, side := range []Side{EntrySide, ExitSide} {
		t.Run(fmt.Sprint(side), func(t *testing.T) {
			backend, driver, plan, now := nftFixture(t, side)
			ctx := t.Context()
			foreign := nftFakeTable{handle: 10, marker: "unrelated"}
			driver.tables["foreign"] = foreign
			driver.next = nftFakeTable{cap: nftCapsule{Plan: plan, State: nftStaged}, handle: 11, marker: backend.tableMarker()}
			if err := backend.FenceClosed(ctx, plan); err != nil {
				t.Fatal(err)
			}
			if len(driver.writes) != 1 || strings.Contains(driver.writes[0], "@lease") || strings.Contains(driver.writes[0], "delete table") {
				t.Fatal("prepare must create closed guards only")
			}
			if err := backend.FenceClosed(ctx, plan); err != nil || len(driver.writes) != 1 {
				t.Fatalf("duplicate prepare mutated nftables: %v", err)
			}
			driver.next.cap = nftCapsule{Plan: plan, State: nftOpened, IfIndex: 12, Cutoff: plan.ValidUntil.Truncate(time.Second)}
			driver.next.handle, driver.next.lease = 12, true
			if err := backend.OpenOwned(ctx, plan); err != nil {
				t.Fatal(err)
			}
			batch := driver.writes[1]
			if !strings.HasPrefix(batch, "delete table inet handle 11\ncreate table") ||
				!strings.Contains(batch, "lease { 12 timeout 29500ms }") ||
				!strings.Contains(batch, "ct direction reply ct state { established, related }") {
				t.Fatal("missing ownership bound, kernel timeout, or reply filter")
			}
			for _, rule := range strings.Split(batch, "\n") {
				if strings.Contains(rule, " accept comment ") && (!strings.Contains(rule, "@lease") || !strings.Contains(rule, "meta time <")) {
					t.Fatalf("unbounded accept: %s", rule)
				}
			}
			if err := backend.OpenOwned(ctx, plan); err != nil || len(driver.writes) != 2 {
				t.Fatalf("open replay extended lease: %v", err)
			}
			*now = plan.ValidUntil
			expired := driver.tables[driver.target]
			expired.lease = false
			driver.tables[driver.target] = expired
			if err := backend.CheckOpen(ctx, plan); !errors.Is(err, ErrNativeGREUnready) {
				t.Fatalf("expired lease accepted: %v", err)
			}
			driver.next = nftFakeTable{cap: nftCapsule{Plan: plan, State: nftSpent}, handle: 13, marker: backend.tableMarker()}
			foreignID := backend.id
			foreignID.StoreID = testID(59)
			if err := backend.FenceForRecovery(ctx, backend.local, foreignID); !errors.Is(err, ErrNativeGREInvalid) || len(driver.writes) != 2 {
				t.Fatalf("recovery accepted another journal identity: %v", err)
			}
			if err := backend.FenceForRecovery(ctx, backend.local, backend.id); err != nil {
				t.Fatal(err)
			}
			if err := backend.CloseOwned(ctx, plan.Owner); err != nil || len(driver.writes) != 3 ||
				!reflect.DeepEqual(driver.tables["foreign"], foreign) {
				t.Fatalf("repeated cleanup touched unrelated state: %v", err)
			}
			if err := backend.OpenOwned(ctx, plan); !errors.Is(err, ErrNativeGREConflict) {
				t.Fatalf("spent owner reopened: %v", err)
			}
			next := cloneNFTPlan(plan)
			next.Owner.Revision++
			next.Owner.AttemptID = testID(58)
			next.ValidUntil = now.Add(30 * time.Second)
			driver.next = nftFakeTable{cap: nftCapsule{Plan: next, State: nftStaged}, handle: 14, marker: backend.tableMarker()}
			if err := backend.FenceClosed(ctx, next); err != nil {
				t.Fatalf("next revision could not reuse the closed guards: %v", err)
			}
			if err := backend.CloseOwned(ctx, plan.Owner); err != nil || len(driver.writes) != 4 ||
				driver.tables[driver.target].cap.Plan.Owner != next.Owner {
				t.Fatalf("old cleanup affected the newer owner: %v", err)
			}
		})
	}
}

func TestNFTFenceRefusesForeignOrInvalidState(t *testing.T) {
	for _, kind := range []string{"foreign-marker", "tampered-rule", "overlap", "other-revision"} {
		t.Run(kind, func(t *testing.T) {
			backend, driver, plan, _ := nftFixture(t, EntrySide)
			name := driver.target
			other := nftFakeTable{cap: nftCapsule{Plan: plan, State: nftStaged}, handle: 12, marker: backend.tableMarker()}
			switch kind {
			case "foreign-marker":
				other.marker = "foreign"
			case "tampered-rule":
				other.tamper = true
			case "overlap":
				other.cap.Plan.Owner.LinkID = testID(57)
				other.cap.Plan.Tunnel.Name = tunnelName(other.cap.Plan.Owner.LinkID)
				name = backend.tableName(other.cap.Plan.Owner.LinkID)
			case "other-revision":
				other.cap.Plan.Owner.Revision++
			}
			driver.tables[name] = other
			if err := backend.FenceClosed(t.Context(), plan); !errors.Is(err, ErrNativeGREConflict) || len(driver.writes) != 0 {
				t.Fatalf("collision changed state: %v", err)
			}
			if !reflect.DeepEqual(driver.tables[name], other) {
				t.Fatal("foreign table changed")
			}
		})
	}
}

func TestNFTExitSNATAndTerminalRules(t *testing.T) {
	_, _, plan, _ := nftFixture(t, ExitSide)
	for _, cutoff := range []time.Time{time.Time{}, plan.ValidUntil} {
		rules := nftFenceRules(plan, cutoff)
		open := !cutoff.IsZero()
		for _, policy := range plan.Policies {
			snat := slices.ContainsFunc(rules, func(r nftRule) bool {
				return r.chain == "srcnat" && strings.Contains(r.line("table", "rule"), "snat ip to "+policy.SNAT.String())
			})
			final := slices.ContainsFunc(rules, func(r nftRule) bool {
				line := r.line("table", "rule")
				return r.chain == "egress" && strings.Contains(line, "ct original ip saddr "+policy.Source.String()) &&
					strings.Contains(line, "ip saddr "+policy.SNAT.String()+"/32") && strings.Contains(line, "@lease")
			})
			deny := slices.ContainsFunc(rules, func(r nftRule) bool {
				return r.chain == "forward" && strings.Contains(r.line("table", "rule"), "ip saddr "+policy.Source.String()+" drop")
			})
			if snat != open || final != open || !deny {
				t.Fatal("SNAT, postrouting validation or terminal deny drift")
			}
		}
	}
}

func TestNFTOnlyLeasedOuterGREMayReturnOnUnderlay(t *testing.T) {
	for _, side := range []Side{EntrySide, ExitSide} {
		_, _, plan, _ := nftFixture(t, side)
		for _, cutoff := range []time.Time{{}, plan.ValidUntil} {
			rules := nftFenceRules(plan, cutoff)
			found := 0
			for i, rule := range rules {
				line := rule.line("table", "rule")
				if !strings.Contains(line, "ip protocol 47") {
					continue
				}
				found++
				if rule.chain != "egress" || i != len(rules)-2 {
					t.Fatal("outer packet exception displaced terminal deny")
				}
				for _, term := range []string{
					"iifname " + strconv.Quote(plan.Tunnel.Name), "meta iif @lease",
					"meta time < " + strconv.Quote(cutoff.UTC().Format(nftClockFormat)),
					"meta oif " + strconv.Itoa(plan.Tunnel.UnderlayIndex) + " ",
					"ip saddr " + plan.Tunnel.LocalOuter.String() + "/32",
					"ip daddr " + plan.Tunnel.RemoteOuter.String() + "/32", "ip protocol 47 accept",
				} {
					if !strings.Contains(line, term) {
						t.Fatalf("outer GRE exception missing %q", term)
					}
				}
			}
			if side == ExitSide {
				last := rules[len(rules)-1]
				if last.chain != "egress" || !strings.Contains(last.line("table", "rule"), "iifname "+strconv.Quote(plan.Tunnel.Name)+" drop") {
					t.Fatal("terminal drop is missing")
				}
			}
			want := 0
			if side == ExitSide && !cutoff.IsZero() {
				want = 1
			}
			if found != want {
				t.Fatal("unexpected GRE exception count")
			}
		}
	}
}

func TestNFTTableNameIsSingleIdentifier(t *testing.T) {
	backend, driver, _, _ := nftFixture(t, ExitSide)
	valid := driver.target
	if !validNFTTableName(valid) {
		t.Fatal("generated name rejected")
	}
	for _, name := range []string{valid + ";", valid[:len(valid)-1] + "\n",
		backend.tablePrefix() + strings.Repeat("A", 32), backend.tablePrefix() + strings.Repeat("0", 33)} {
		if validNFTTableName(name) {
			t.Fatal("noncanonical nft identifier accepted")
		}
	}
}
