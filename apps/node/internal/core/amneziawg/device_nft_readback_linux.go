//go:build linux

package amneziawg

import (
	"context"
	"encoding/json"
	"net/netip"
	"reflect"
	"time"
)

// Compare kernel output to the intended hooks, rule order, IPs and both
// timers. A successful nft exit code alone is not a receipt.
type nftObject = map[string]any

func (d *NFTDeviceFence) readBack(ctx context.Context, leases []DeviceFenceLease) error {
	data, err := d.nft(ctx, "", "-j", "-a", "-nn", "list", "table", "inet", d.table)
	if err != nil || !d.matches(data, leases, time.Now()) {
		return errDeviceFence
	}
	return nil
}

// Verify the old hooks before replacing any rules. A failed extension
// can leave an empty activation set, which may be removed but never reused.
func (d *NFTDeviceFence) readPrior(ctx context.Context, p nftUpdate, prepared bool) error {
	data, err := d.nft(ctx, "", "-j", "-a", "-nn", "list", "table", "inet", d.table)
	if err != nil || !d.matchesState(data, nil, time.Now(), &p, prepared) {
		return errDeviceFence
	}
	return nil
}

func (d *NFTDeviceFence) matches(data []byte, leases []DeviceFenceLease, now time.Time) bool {
	return d.matchesState(data, leases, now, nil, false)
}

func (d *NFTDeviceFence) matchesState(data []byte, leases []DeviceFenceLease, now time.Time, prior *nftUpdate, prepared bool) bool {
	var reply struct {
		Entries []map[string]nftObject `json:"nftables"`
	}
	if json.Unmarshal(data, &reply) != nil {
		return false
	}
	want := make(map[netip.Addr]time.Time, len(leases))
	for _, v := range leases {
		if _, dup := want[v.IP]; dup || nftRemaining(v, now) <= 0 {
			return false
		}
		want[v.IP] = v.Until
	}
	sets := make(map[string]nftPeer, 2*len(d.peers))
	dropping := make(map[string]bool)
	if prior != nil {
		if len(prior.renew) == 0 {
			for _, v := range prior.removed {
				dropping[v.key] = true
			}
		}
		if prepared {
			for _, v := range prior.incoming() {
				sets[v.key+"_limit"] = v
			}
		}
	}
	for _, v := range d.peers {
		if end, ok := want[v.IP]; ok {
			if end != v.Until {
				return false
			}
			delete(want, v.IP)
		} else if prior == nil && nftRemaining(v.DeviceFenceLease, now) > 0 {
			return false
		}
		sets[v.key] = v
		sets[v.key+"_limit"] = v
	}
	if len(want) != 0 {
		return false
	}
	chains := map[string]nftObject{d.owner: {}}
	rules := map[string][]any{}
	for _, s := range nftDirections {
		chain := "guard_" + s.index
		chains[chain] = nftObject{"type": "filter", "hook": s.hook, "prio": float64(s.priority), "policy": "accept"}
		index, name := nftMeta(s.index), nftMeta(s.index+"name")
		address := nftObject{"payload": nftObject{"protocol": "ip", "field": s.address}}
		guard := nftMatch(name, "==", d.name)
		onLink := nftMatch(index, "==", d.name)
		counter := nftObject{"counter": nil}
		drop := nftObject{"drop": nil}
		var exprs []any
		if !d.beforeLink {
			exprs = append(exprs, []any{onLink, nftMatch(name, "!=", d.name), counter, drop})
		}
		for _, v := range d.peers {
			exprs = append(exprs, []any{guard, onLink, nftMatch(address, "==", v.IP.String()), nftMatch(address, "==", "@"+v.key), nftMatch(address, "==", "@"+v.key+"_limit"),
				nftMatch(nftMeta("time"), "<", v.Until.UTC().Format(time.DateTime)), counter, nftObject{"return": nil}})
		}
		rules[chain] = append(exprs, []any{guard, counter, drop})
	}

	found := false
	for _, record := range reply.Entries {
		if len(record) != 1 {
			return false
		}
		for kind, obj := range record {
			if kind == "metainfo" {
				continue
			}
			if obj["family"] != "inet" {
				return false
			}
			delete(obj, "family")
			delete(obj, "handle")
			if kind == "table" {
				if found || len(obj) != 2 || obj["name"] != d.table || obj["comment"] != d.owner {
					return false
				}
				found = true
				continue
			}
			if obj["table"] != d.table {
				return false
			}
			delete(obj, "table")
			name, _ := obj["name"].(string)
			delete(obj, "name")
			switch kind {
			case "chain":
				if !reflect.DeepEqual(obj, chains[name]) {
					return false
				}
				delete(chains, name)
			case "set":
				peer, ok := sets[name]
				if !ok || !validNFTSet(obj, peer, now, name != peer.key, dropping[peer.key]) {
					return false
				}
				delete(sets, name)
			case "rule":
				chain, _ := obj["chain"].(string)
				expr, _ := obj["expr"].([]any)
				if len(obj) != 2 || len(rules[chain]) == 0 || len(expr) < 2 {
					return false
				}
				ctr, _ := expr[len(expr)-2].(nftObject)
				if _, ok := ctr["counter"].(nftObject); !ok {
					return false
				}
				ctr["counter"] = nil
				if !reflect.DeepEqual(expr, rules[chain][0]) {
					return false
				}
				rules[chain] = rules[chain][1:]
			default:
				return false
			}
		}
	}
	return found && len(sets) == 0 && len(chains) == 0 && len(rules["guard_iif"])+len(rules["guard_oif"]) == 0
}

func nftMeta(key string) nftObject { return nftObject{"meta": nftObject{"key": key}} }
func nftMatch(field nftObject, op string, right string) nftObject {
	return nftObject{"match": nftObject{"left": field, "op": op, "right": right}}
}

func validNFTSet(obj nftObject, peer nftPeer, now time.Time, limit, dropping bool) bool {
	elements, parsed := obj["elem"].([]any)
	if _, present := obj["elem"]; present && !parsed {
		return false
	}
	delete(obj, "elem")
	if !reflect.DeepEqual(obj, nftObject{"type": "ipv4_addr", "flags": []any{"timeout", "dynamic"}, "timeout": float64(120), "size": float64(2)}) {
		return false
	}
	// Expired sets may already have been collected. Both rules still carry
	// the original, absolute (UTC) cutoff on each read.
	if len(elements) == 0 && (dropping || nftRemaining(peer.DeviceFenceLease, now) <= 0) {
		return true
	}
	if len(elements) != 2 {
		return false
	}
	expected := map[string]bool{peer.IP.String(): true, "127.0.0.1": true}
	left := float64(nftRemaining(peer.DeviceFenceLease, now)) / 1000
	lower := left - 1
	if limit {
		lower -= nftLimitMargin.Seconds()
	}
	for _, elem := range elements {
		outer, _ := elem.(nftObject)
		value, _ := outer["elem"].(nftObject)
		address, _ := value["val"].(string)
		expires, ok := value["expires"].(float64)
		ttl, has := value["timeout"].(float64)
		// nft rounds down to whole seconds. The hard timer was armed
		// before publication and is never restarted when a rule changes.
		if !expected[address] || !has || !ok || expires < 0 || expires > ttl+1 || ttl > 120 || expires > left+1 || expires < lower {
			return false
		}
		delete(expected, address)
	}
	return true
}
