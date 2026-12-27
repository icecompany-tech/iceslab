package nativegre

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/netip"
	"slices"
	"testing"
	"time"
)

type inventoryFakeNFT struct{ *nftFake }

func (d inventoryFakeNFT) InterfaceIndex(ctx context.Context, name string) (int, error) {
	if name == d.next.cap.Plan.Tunnel.Name {
		return 92, nil
	}
	return d.nftFake.InterfaceIndex(ctx, name)
}

func partitionFixture(t *testing.T, phase Phase) (inventoryJournalFixture, *inventoryVerifier) {
	t.Helper()
	f := newInventoryJournalFixture(t, phase)
	fence := f.runtime.fence.(*LinuxNFTFence)
	fence.driver = inventoryFakeNFT{f.nft}
	policy := f.drawing.Fence
	delete(f.nft.tables, f.nft.target)
	f.nft.next = nftFakeTable{cap: nftCapsule{Plan: policy, State: nftStaged}, marker: fence.tableMarker(), handle: 7}
	if err := fence.FenceClosed(t.Context(), policy); err != nil {
		t.Fatal(err)
	}
	if phase == Active {
		f.nft.next.cap = nftCapsule{Plan: policy, State: nftOpened, IfIndex: 92, Cutoff: policy.ValidUntil.Truncate(time.Second)}
		f.nft.next.handle, f.nft.next.lease = 8, true
		if err := fence.OpenOwned(t.Context(), policy); err != nil {
			t.Fatal(err)
		}
	}
	return f, &inventoryVerifier{runtime: f.runtime, routes: f.routes, fence: fence}
}

func inventoryRuleset(t *testing.T, nft *nftFake, extra string) []byte {
	t.Helper()
	raw, err := nft.Table(t.Context(), nft.target)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := nftRows(raw)
	if err != nil {
		t.Fatal(err)
	}
	metadata := map[string]json.RawMessage{"metainfo": json.RawMessage(`{"json_schema_version":1}`)}
	rows = append([]map[string]json.RawMessage{metadata}, rows...)
	if extra != "" {
		var row map[string]json.RawMessage
		if err := json.Unmarshal([]byte(extra), &row); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	data, err := json.Marshal(map[string]any{"nftables": rows})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestInventoryPartitionNAT(t *testing.T) {
	ctx := t.Context()
	for _, phase := range []Phase{Prepared, Active} {
		f, v := partitionFixture(t, phase)
		owners, err := v.owners(ctx)
		if err != nil || len(owners) != 1 || owners[0].phase != phase {
			t.Fatalf("owner receipts: %v", err)
		}
		ip := f.drawing.Fence.Policies[0].SNAT
		// The same table name in the ip family and a different inet table
		// both remain occupied even with the same translated source.
		for _, location := range []string{`"family":"ip","table":"` + owners[0].table + `"`, `"family":"inet","table":"foreign"`} {
			rule := `{"rule":{` + location + `,"chain":"post","expr":[{"snat":{"addr":"` + ip.String() + `"}}]}}`
			parts, spent, err := partitionSNAT(ctx, inventoryRuleset(t, f.nft, rule), owners, v.fence)
			if err != nil || len(spent) != 0 || len(parts) != 2 || !slices.Equal(parts[0], []netip.Addr{ip}) || !slices.Contains(parts[1], ip) {
				t.Fatalf("foreign NAT lost, phase=%d: %v", phase, err)
			}
		}
		table := f.nft.tables[f.nft.target]
		changed := table
		changed.handle++
		f.nft.tables[f.nft.target] = changed
		data := inventoryRuleset(t, f.nft, "")
		if parts, _, err := partitionSNAT(ctx, data, owners, v.fence); err == nil || parts != nil {
			t.Fatal("replacement handle accepted")
		}
		changed = table
		changed.tamper = true
		f.nft.tables[f.nft.target] = changed
		if parts, _, err := partitionSNAT(ctx, inventoryRuleset(t, f.nft, ""), owners, v.fence); err == nil || parts != nil {
			t.Fatal("tampered chain accepted")
		}
		f.nft.tables[f.nft.target] = table
		f.nft.fail = errors.New("lost acknowledgement")
		if err := v.fence.CloseOwned(ctx, f.record.Owner); err == nil {
			t.Fatal("lost ACK accepted")
		}
		if got, err := v.owners(ctx); err == nil || got != nil {
			t.Fatal("prior transaction receipt survived ambiguous write")
		}
	}
}

func TestInventoryPartitionJournalFence(t *testing.T) {
	for _, mode := range []string{"confirmed", "revoked", "changed dump", "lost route", "lost nft receipt", "replaced handle", "unrepresented slot"} {
		t.Run(mode, func(t *testing.T) {
			f, v := partitionFixture(t, Active)
			s := &LinuxInventory{verifier: v, now: func() time.Time { return *f.now }}
			calls := 0
			s.partition = func(ctx context.Context, owners []inventoryOwner, fence *LinuxNFTFence) ([]NativeGRELocalResources, []nftSnapshot, error) {
				calls++
				if len(owners) != 1 || len(owners[0].objects) != len(f.kernel.objects) || owners[0].alias == "" {
					t.Fatal("invalid partition authority")
				}
				out := []NativeGRELocalResources{{Tables: []uint32{255}}, {Tables: []uint32{360, 361}}}
				if calls == 2 {
					switch mode {
					case "revoked":
						closing := Record{Phase: Closing, Owner: f.record.Owner, ValidUntil: f.record.ValidUntil}
						if err := storeInventoryJournalRecord(ctx, f.runtime.journal, closing); err != nil {
							t.Fatal(err)
						}
					case "changed dump":
						out[0].Tables = []uint32{360}
					case "lost route":
						clear(f.kernel.objects)
					case "replaced handle":
						table := f.nft.tables[f.nft.target]
						table.handle++
						f.nft.tables[f.nft.target] = table
					case "unrepresented slot":
						extra := Record{Owner: f.record.Owner, Phase: Preparing, ValidUntil: f.record.ValidUntil}
						extra.Owner.LinkID = testID(87)
						if err := storeInventoryJournalRecord(ctx, f.runtime.journal, extra); err != nil {
							t.Fatal(err)
						}
					case "lost nft receipt":
						clear(fence.receipts)
					}
				}
				return out, nil, nil
			}
			general, claims, retained, err := s.observe(t.Context())
			if mode != "confirmed" {
				if err == nil || retained != nil || claims != nil || general.Tables != nil {
					t.Fatal("partial observation escaped")
				}
				return
			}
			o := f.record.Owner
			if err != nil || calls != 2 || !slices.Equal(general.Tables, []uint32{255}) || len(claims) != 1 ||
				claims[0].Resources.NodeID != o.NodeID || claims[0].LinkID != o.LinkID || claims[0].AttemptID != o.AttemptID ||
				claims[0].Revision != "1" || claims[0].PlanSHA256 != hex.EncodeToString(o.Digest[:]) {
				t.Fatalf("bad owner projection: %v", err)
			}
		})
	}
}

func TestInventoryPartitionSpentReservation(t *testing.T) {
	f, v := partitionFixture(t, Active)
	ctx := t.Context()
	if got, _, err := partitionSNAT(ctx, inventoryRuleset(t, f.nft, ""), nil, v.fence); err == nil || got != nil {
		t.Fatal("unacknowledged active table accepted")
	}
	plan := f.drawing.Fence
	f.nft.next = nftFakeTable{cap: nftCapsule{Plan: plan, State: nftSpent}, marker: v.fence.tableMarker(), handle: 19}
	if err := v.fence.CloseOwned(ctx, plan.Owner); err != nil {
		t.Fatal(err)
	}
	if len(v.fence.inventoryReceipts()) != 0 {
		t.Fatal("spent table retained a live receipt")
	}
	ip := plan.Policies[0].SNAT
	for _, other := range []string{"", `{"rule":{"family":"ip","table":"other","chain":"post","expr":[{"snat":{"addr":"` + ip.String() + `"}}]}}`} {
		parts, spent, err := partitionSNAT(ctx, inventoryRuleset(t, f.nft, other), nil, v.fence)
		if err != nil || len(parts) != 1 || len(spent) != 1 || slices.Contains(parts[0], ip) != (other != "") {
			t.Fatalf("spent reservation lost or confused with a translation: %v", err)
		}
		if other == "" {
			if got, err := v.retainedClaims(ctx, spent, &NativeGRELocalResources{}); err == nil || got != nil {
				t.Fatal("unconfirmed closure accepted")
			}
			rec := f.record
			rec.Phase, rec.ProbeSHA = Closing, [32]byte{}
			if err := storeInventoryJournalRecord(ctx, f.runtime.journal, rec); err != nil {
				t.Fatal(err)
			}
			rec.Phase = Closed
			if err := storeInventoryJournalRecord(ctx, f.runtime.journal, rec); err != nil {
				t.Fatal(err)
			}
		}
		retained, err := v.retainedClaims(ctx, spent, &NativeGRELocalResources{})
		if err != nil || len(retained) != 1 || retained[0].LinkID != plan.Owner.LinkID ||
			len(retained[0].Resources.SNAT) != len(plan.Policies) || retained[0].Resources.SNAT[0] != ip ||
			retained[0].Resources.Routes[0] != plan.Policies[0].Source || !validRetainedResources(retained[0].Resources) {
			t.Fatalf("wrong retained claim: %v", err)
		}
	}
	advance := Record{Owner: plan.Owner, Phase: Closed, ValidUntil: plan.ValidUntil}
	advance.Owner.Revision++
	advance.Owner.AttemptID = testID(107)
	if err := storeInventoryJournalRecord(ctx, f.runtime.journal, advance); err != nil {
		t.Fatal(err)
	}
	_, spent, err := partitionSNAT(ctx, inventoryRuleset(t, f.nft, ""), nil, v.fence)
	if err != nil {
		t.Fatal(err)
	}
	general := NativeGRELocalResources{SNAT: []netip.Addr{ip}, Routes: []netip.Prefix{plan.Policies[0].Source}}
	got, err := v.retainedClaims(ctx, spent, &general)
	if err != nil || len(got) != 0 || len(general.Tunnels) != 1 || len(general.SNAT) != len(plan.Policies) ||
		!slices.Contains(general.Routes, plan.Tunnel.LocalInner.Masked()) || !slices.Contains(general.Routes, plan.Policies[0].Source) || len(general.Routes) != len(plan.Policies)+1 {
		t.Fatalf("early revoke erased spent reservations or granted a stale exemption: %v", err)
	}
	table := f.nft.tables[f.nft.target]
	table.tamper = true
	f.nft.tables[f.nft.target] = table
	if got, _, err := partitionSNAT(ctx, inventoryRuleset(t, f.nft, ""), nil, v.fence); err == nil || got != nil {
		t.Fatal("invalid spent metadata accepted")
	}
}
