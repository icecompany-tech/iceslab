// Code generated from packages/contract/native_gre_inventory.go. DO NOT EDIT.

package nativegre

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	NativeGREInventoryPath     = "/gre/native/inventory"
	NativeGREInventorySchema   = 1
	NativeGREInventoryMaxAge   = 15 * time.Second
	NativeGREInventoryMaxBytes = 1 << 20
)

// NativeGREInventory identifies the endpoint process and its resource claims.
// A snapshot alone is never an approval, a successful probe, or an ACK.
type NativeGREInventory struct {
	// Retained identifies deny-only tables whose journal owner is closed.
	// Their reserved selectors are never evidence of a live installation.
	Retained    []NativeGREManagedClaim `json:"retained,omitempty"`
	Managed     []NativeGREManagedClaim `json:"managed,omitempty"`
	Schema      int                     `json:"schema"`
	NodeID      uuid.UUID               `json:"nodeId"`
	Generation  uuid.UUID               `json:"generation"`
	Revision    string                  `json:"revision"`
	ObservedAt  time.Time               `json:"observedAt"`
	NativeGREv1 bool                    `json:"nativeGREv1"`
	Resources   NativeGRELocalResources `json:"resources"`
}

// NativeGREManagedClaim partitions physically verified objects by their
// journal owner. Unattributed and ambiguous objects always remain in Resources.
// A local observation, never the requester, supplies this partition.
type NativeGREManagedClaim struct {
	// ActiveUntil is the upper cutoff of a live permit observed in this
	// snapshot. A prepared, retained or legacy claim cannot prove admission.
	ActiveUntil *time.Time              `json:"activeUntil,omitempty"`
	LinkID      uuid.UUID               `json:"linkId"`
	AttemptID   uuid.UUID               `json:"attemptId"`
	Revision    string                  `json:"revision"`
	PlanSHA256  string                  `json:"planSha256"`
	Resources   NativeGRELocalResources `json:"resources"`
}

func inventorySet[T comparable](values []T, valid func(T) bool) bool {
	if values == nil || len(values) > 16384 {
		return false
	}
	seen := make(map[T]struct{}, len(values))
	for _, v := range values {
		if _, exists := seen[v]; exists || !valid(v) {
			return false
		}
		seen[v] = struct{}{}
	}
	return true
}

func (s NativeGREInventory) Validate(expected uuid.UUID, now time.Time) error {
	if s.Schema != NativeGREInventorySchema || expected == uuid.Nil || s.NodeID != expected || s.Resources.NodeID != expected || s.Generation == uuid.Nil ||
		!nativeGRERevision(s.Revision) || now.IsZero() || s.ObservedAt.IsZero() || s.ObservedAt.Location() != time.UTC || s.ObservedAt.After(now) ||
		now.Sub(s.ObservedAt) >= NativeGREInventoryMaxAge {
		return ErrNativeGREInvalid
	}
	if !validInventoryResources(s.Resources) || len(s.Managed)+len(s.Retained) > 4096 {
		return ErrNativeGREInvalid
	}
	seen := map[uuid.UUID]bool{}
	for i, c := range append(slices.Clip(s.Managed), s.Retained...) {
		if until := c.ActiveUntil; until != nil {
			if i >= len(s.Managed) || until.Location() != time.UTC || until.Nanosecond() != 0 || !now.Before(*until) || until.Sub(s.ObservedAt) > NativeGRELifetime {
				return ErrNativeGREInvalid
			}
		}
		if i >= len(s.Managed) && !validRetainedResources(c.Resources) {
			return ErrNativeGREInvalid
		}
		if c.LinkID == uuid.Nil || seen[c.LinkID] || c.AttemptID == uuid.Nil || !nativeGRERevision(c.Revision) || len(c.PlanSHA256) != 64 || strings.ToLower(c.PlanSHA256) != c.PlanSHA256 || c.Resources.NodeID != expected || len(c.Resources.AssignedSNAT) != 0 || !validInventoryResources(c.Resources) {
			return ErrNativeGREInvalid
		}
		if _, err := hex.DecodeString(c.PlanSHA256); err != nil {
			return ErrNativeGREInvalid
		}
		seen[c.LinkID] = true
	}
	return nil
}

func validRetainedResources(r NativeGRELocalResources) bool {
	return len(r.Tunnels) == 1 && r.Tunnels[0].Key != 0 && len(r.Addresses) == 1 && nativeGREIPv4(r.Addresses[0]) &&
		len(r.Tables) == 0 && len(r.Priorities) == 0 && len(r.Routes) > 0 && len(r.Routes) <= nativeGREMaxPolicies &&
		(len(r.SNAT) == 0 || len(r.SNAT) == len(r.Routes))
}

func validInventoryResources(r NativeGRELocalResources) bool {
	// Include built-in priorities and tables when present. These are claims
	// observed on a host, not the slots allowed for a fresh installation.
	if !inventorySet(r.Tables, func(v uint32) bool { return v > 0 }) || !inventorySet(r.Priorities, func(uint32) bool { return true }) ||
		!inventorySet(r.Tunnels, func(c NativeGRETunnelClaim) bool {
			return nativeGREIPv4(c.LocalOuter) && nativeGREIPv4(c.RemoteOuter) && c.LocalOuter != c.RemoteOuter
		}) ||
		!inventorySet(r.Routes, func(p netip.Prefix) bool { return p.IsValid() && p.Addr().Is4() && p.Bits() > 0 && p == p.Masked() }) ||
		!inventorySet(r.Addresses, func(a netip.Addr) bool { return a.Is4() && !a.IsUnspecified() }) ||
		!inventorySet(r.SNAT, nativeGREIPv4) || !inventorySet(r.AssignedSNAT, nativeGREIPv4) {
		return false
	}
	return true
}

// inventoryFields rejects duplicate keys (including escape aliases), unknown
// and missing keys and nulls before typed decoding. Empty arrays are explicit.
func inventoryFields(raw []byte, keys ...string) (map[string]json.RawMessage, bool) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]json.RawMessage, len(keys))
	for d.More() {
		k, err := d.Token()
		key, ok := k.(string)
		if err != nil || !ok || fields[key] != nil || !slices.Contains(keys, key) {
			return nil, false
		}
		var v json.RawMessage
		if d.Decode(&v) != nil || bytes.Equal(v, []byte("null")) {
			return nil, false
		}
		fields[key] = v
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') || len(fields) != len(keys) {
		return nil, false
	}
	_, err := d.Token()
	return fields, err == io.EOF
}

// DecodeNativeGREInventory never returns a partially decoded resource set.
func DecodeNativeGREInventory(body []byte, expected uuid.UUID, now time.Time) (NativeGREInventory, error) {
	var zero, s NativeGREInventory
	if len(body) > NativeGREInventoryMaxBytes || !utf8.Valid(body) {
		return zero, ErrNativeGREInvalid
	}
	f, ok := inventoryFields(body, "schema", "nodeId", "generation", "revision", "observedAt", "nativeGREv1", "resources")
	if !ok {
		for _, optional := range [][]string{{"managed"}, {"retained"}, {"managed", "retained"}} {
			keys := []string{"schema", "nodeId", "generation", "revision", "observedAt", "nativeGREv1", "resources"}
			f, ok = inventoryFields(body, append(keys, optional...)...)
			if ok {
				break
			}
		}
		if !ok {
			return zero, ErrNativeGREInvalid
		}
	}
	if !closedInventoryResources(f["resources"], f["nodeId"]) {
		return zero, ErrNativeGREInvalid
	}
	for _, field := range []string{"managed", "retained"} {
		v, found := f[field]
		if !found {
			continue
		}
		var claims []json.RawMessage
		if json.Unmarshal(v, &claims) != nil || len(claims) > 4096 {
			return zero, ErrNativeGREInvalid
		}
		for _, raw := range claims {
			c, valid := inventoryFields(raw, "linkId", "attemptId", "revision", "planSha256", "resources")
			if !valid && field == "managed" {
				c, valid = inventoryFields(raw, "linkId", "attemptId", "revision", "planSha256", "resources", "activeUntil")
				var deadline time.Time
				if !valid || json.Unmarshal(c["activeUntil"], &deadline) != nil || string(c["activeUntil"]) != strconv.Quote(deadline.UTC().Format(time.RFC3339)) {
					return zero, ErrNativeGREInvalid
				}
			}
			if !valid || !closedInventoryResources(c["resources"], f["nodeId"]) {
				return zero, ErrNativeGREInvalid
			}
			for _, key := range []string{"linkId", "attemptId"} {
				var id uuid.UUID
				if json.Unmarshal(c[key], &id) != nil || string(c[key]) != `"`+id.String()+`"` {
					return zero, ErrNativeGREInvalid
				}
			}
		}
	}
	if json.Unmarshal(body, &s) != nil || s.Validate(expected, now) != nil {
		return zero, ErrNativeGREInvalid
	}
	var observed string
	if json.Unmarshal(f["observedAt"], &observed) != nil || !strings.HasSuffix(observed, "Z") ||
		string(f["nodeId"]) != `"`+s.NodeID.String()+`"` ||
		string(f["generation"]) != `"`+s.Generation.String()+`"` {
		return zero, ErrNativeGREInvalid
	}
	return s, nil
}

func closedInventoryResources(raw json.RawMessage, nodeID json.RawMessage) bool {
	r, ok := inventoryFields(raw, "nodeId", "tunnels", "routes", "addresses", "snat", "assignedSnat", "tables", "priorities")
	if !ok || !bytes.Equal(r["nodeId"], nodeID) {
		return false
	}
	var tunnels []json.RawMessage
	if json.Unmarshal(r["tunnels"], &tunnels) != nil || len(tunnels) > 16384 {
		return false
	}
	for _, v := range tunnels {
		if _, ok := inventoryFields(v, "localOuter", "remoteOuter", "key"); !ok {
			return false
		}
	}
	// A null integer in an array would otherwise silently become priority 0.
	for _, key := range []string{"tables", "priorities"} {
		var values []*uint32
		if json.Unmarshal(r[key], &values) != nil || slices.Contains(values, nil) {
			return false
		}
	}
	return true
}
