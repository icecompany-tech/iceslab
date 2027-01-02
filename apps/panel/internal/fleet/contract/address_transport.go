package contract

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// ReadAddressInventory reads a cached snapshot through the same registered mTLS
// channel as health. Persistence checks the generation, revision and age against
// the previous observation before replacing any evidence.
func (t *UserTransport) ReadAddressInventory(ctx context.Context, id uuid.UUID) (wire.AddressSnapshot, error) {
	var raw json.RawMessage
	if _, err := t.pollRead(ctx, id, wire.AddressInventoryPath, 1<<20, &raw); err != nil {
		var status *AgentError
		if errors.As(err, &status) && status.Status == 404 {
			return wire.AddressSnapshot{}, ErrAgentUnsupported
		}
		return wire.AddressSnapshot{}, err
	}
	var snapshot wire.AddressSnapshot
	if !inventoryShape(raw) || json.Unmarshal(raw, &snapshot) != nil || !inventoryValid(snapshot, id) {
		return wire.AddressSnapshot{}, ErrAgentUnconfirmed
	}
	return snapshot, nil
}

// Ordinary JSON decoding accepts null for scalar fields, ignores unknown keys
// and silently prefers the last of two spellings. Check every object first.
func inventoryObject(raw []byte, keys ...string) (map[string]json.RawMessage, bool) {
	fields, ok := agentFields(raw, true, keys...)
	if !ok {
		return nil, false
	}
	for _, v := range fields {
		if bytes.Equal(v, []byte("null")) {
			return nil, false
		}
	}
	return fields, true
}

func inventoryShape(raw []byte) bool {
	root, ok := inventoryObject(raw, "schema", "nodeId", "generation", "revision", "observedAt", "addresses", "routes")
	if !ok {
		return false
	}
	var addresses, routes []json.RawMessage
	if json.Unmarshal(root["addresses"], &addresses) != nil || json.Unmarshal(root["routes"], &routes) != nil {
		return false
	}
	for _, address := range addresses {
		fields, ok := inventoryObject(address, "id", "interface", "localIp", "prefixLength", "up", "kind", "observations")
		var probes []json.RawMessage
		if !ok || json.Unmarshal(fields["observations"], &probes) != nil || len(probes) > 2 {
			return false
		}
		for _, p := range probes {
			if _, ok := inventoryObject(p, "observer", "publicIp", "status"); !ok {
				return false
			}
		}
	}
	for _, r := range routes {
		if _, ok := inventoryObject(r, "interface", "destination", "gateway", "table"); !ok {
			return false
		}
	}
	return true
}

func inventoryUUID(s string) bool {
	id, err := uuid.Parse(s)
	return err == nil && id != uuid.Nil && id.String() == s
}

func inventoryLabel(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if r < '!' || r > '~' || r == '/' || r == '\\' {
			return false
		}
	}
	return true
}

func inventoryValid(s wire.AddressSnapshot, node uuid.UUID) bool {
	if s.Schema != 1 || node == uuid.Nil || s.NodeID != node.String() || !inventoryUUID(s.Generation) {
		return false
	}
	rev, err := strconv.ParseUint(s.Revision, 10, 64)
	if err != nil || rev == 0 || strconv.FormatUint(rev, 10) != s.Revision {
		return false
	}
	when, err := time.Parse(time.RFC3339Nano, s.ObservedAt)
	if err != nil || when.IsZero() || when.Year() < 1 || len(s.ObservedAt) < 20 || s.ObservedAt[13] != ':' || !strings.HasSuffix(s.ObservedAt, "Z") || strings.Contains(s.ObservedAt, ",") {
		return false
	}
	ids := make(map[string]bool, len(s.Addresses))
	sources := make(map[[2]string]bool, len(s.Addresses))
	for _, a := range s.Addresses {
		source := [2]string{a.Interface, a.LocalIP}
		if !inventoryUUID(a.ID) || ids[a.ID] || sources[source] || !inventoryLabel(a.Interface) {
			return false
		}
		ids[a.ID], sources[source] = true, true
		ip, err := netip.ParseAddr(a.LocalIP)
		if err != nil || ip.Is4In6() || ip.Zone() != "" || ip.String() != a.LocalIP || a.PrefixLength < 0 || a.PrefixLength > ip.BitLen() {
			return false
		}
		switch a.Kind {
		case "host", "internal", "tunnel", "container", "unknown":
		default:
			return false
		}
		seen := make(map[string]bool)
		for _, p := range a.Observations {
			key := strings.ToLower(p.Observer)
			if !p.Valid() || seen[key] {
				return false
			}
			seen[key] = true
		}
	}
	routes := make(map[wire.AddressRoute]bool, len(s.Routes))
	for _, r := range s.Routes {
		if !inventoryLabel(r.Interface) || !inventoryLabel(r.Table) || routes[r] {
			return false
		}
		routes[r] = true
		dst, err := netip.ParsePrefix(r.Destination)
		if err != nil || dst.Addr().Is4In6() || dst.Masked().String() != r.Destination {
			return false
		}
		if r.Gateway != "" {
			gw, err := netip.ParseAddr(r.Gateway)
			if err != nil || gw.Zone() != "" || gw.String() != r.Gateway || gw.Is4In6() || gw.BitLen() != dst.Addr().BitLen() {
				return false
			}
		}
	}
	return true
}
