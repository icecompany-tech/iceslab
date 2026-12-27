package nativegre

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"strings"
)

// Read all tables, including tables outside the native GRE installation.
// Never infer ownership from a name, a comment, or an address match.
func (n *LinuxNFTCommand) inventoryNAT(ctx context.Context) ([]netip.Addr, bool, error) {
	raw, err := n.run(ctx, nil, "-j", "-a", "-nn", "list", "ruleset")
	if err != nil {
		return nil, false, err
	}
	addresses, err := inventorySNAT(raw)
	if err != nil {
		return nil, false, err
	}
	// An xtables-legacy NAT table is invisible to nft. An unprivileged
	// namespace may not be able to inspect this file. In both cases withhold
	// ALL eligible addresses, even when nft reports an empty ruleset.
	return addresses, legacyNATClear(), nil
}

func legacyNATClear() bool {
	names, err := os.ReadFile("/proc/thread-self/net/ip_tables_names")
	return err == nil && !slices.Contains(strings.Fields(string(names)), "nat")
}

func inventoryNFTRows(body []byte) ([]map[string]json.RawMessage, error) {
	if len(body) > maxNFTOutput {
		return nil, ErrNFTFence
	}
	d := json.NewDecoder(bytes.NewReader(body))
	if !uniqueNFTKeys(d, 0) {
		return nil, ErrNFTFence
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, ErrNFTFence
	}
	if _, ok := inventoryFields(body, "nftables"); !ok {
		return nil, ErrNFTFence
	}
	rows, err := nftRows(body)
	if err != nil || len(rows) == 0 {
		return nil, ErrNFTFence
	}
	var meta struct {
		Schema int `json:"json_schema_version"`
	}
	if len(rows[0]) != 1 || json.Unmarshal(rows[0]["metainfo"], &meta) != nil || meta.Schema != 1 {
		return nil, ErrNFTFence
	}
	return rows[1:], nil
}

func inventorySNAT(body []byte) ([]netip.Addr, error) {
	parts, _, err := partitionSNAT(context.Background(), body, nil, nil)
	if err != nil {
		return nil, err
	}
	return parts[0], nil
}

// Keep all rows, including rows outside our installation. Before accepting
// even one managed SNAT, revalidate the entire owning table in this dump.
func partitionSNAT(ctx context.Context, body []byte, owners []inventoryOwner, f *LinuxNFTFence) ([][]netip.Addr, []nftSnapshot, error) {
	rows, err := inventoryNFTRows(body)
	if err != nil {
		return nil, nil, err
	}
	retained := make(map[string][]map[string]json.RawMessage)
	prefix := ""
	if f != nil {
		prefix = f.tablePrefix()
	}
	tables := make(map[string]int, len(owners))
	managed := make([][]map[string]json.RawMessage, len(owners))
	parts := make([][]netip.Addr, len(owners)+1)
	for i, o := range owners {
		if f == nil || o.handle == 0 || o.table != f.tableName(o.drawing.Fence.Owner.LinkID) || tables[o.table] != 0 {
			return nil, nil, ErrNativeGREConflict
		}
		tables[o.table] = i + 1
	}
	for _, row := range rows {
		if len(row) != 1 {
			return nil, nil, ErrNFTFence
		}
		for key, value := range row {
			var ref struct{ Family, Name, Table string }
			if json.Unmarshal(value, &ref) != nil || ref.Family == "" {
				return nil, nil, ErrNFTFence
			}
			name := ref.Table
			if key == "table" {
				name = ref.Name
			}
			if name == "" {
				return nil, nil, ErrNFTFence
			}
			if part := tables[name]; ref.Family == "inet" && part != 0 {
				managed[part-1] = append(managed[part-1], row)
				continue
			}
			if prefix != "" && ref.Family == "inet" && strings.HasPrefix(name, prefix) {
				retained[name] = append(retained[name], row)
				continue
			}
			switch key {
			case "table", "chain", "set", "map", "element", "counter", "quota", "limit", "flowtable", "ct helper", "ct timeout", "ct expectation":
			case "rule":
				addresses, err := ruleSNAT(value)
				if err != nil {
					return nil, nil, err
				}
				parts[0] = append(parts[0], addresses...)
			default:
				return nil, nil, ErrNFTFence
			}
		}
	}
	// A spent table still participates in FenceClosed conflict checks. Keep
	// its reservation occupied but never publish a managed claim for it.
	// Only actual foreign translations suppress other eligible addresses.
	spent := make([]nftSnapshot, 0, len(retained))
	for name, group := range retained {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		snapshot, err := f.verifyTableRows(ctx, nftTable{Name: name, Family: "inet"}, group)
		if err != nil || snapshot.capsule.State != nftSpent || snapshot.lease {
			return nil, nil, ErrNativeGREConflict
		}
		spent = append(spent, snapshot)
	}
	slices.SortFunc(spent, func(a, b nftSnapshot) int { return strings.Compare(a.name, b.name) })
	slices.SortFunc(parts[0], netip.Addr.Compare)
	parts[0] = slices.Compact(parts[0])
	for i, o := range owners {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		snapshot, err := f.verifyTableRows(ctx, nftTable{Name: o.table, Family: "inet", Handle: o.handle}, managed[i])
		if err != nil {
			return nil, nil, err
		}
		plan := o.drawing.Fence
		if !reflect.DeepEqual(snapshot.capsule.Plan, plan) || !f.now().Before(plan.ValidUntil) {
			return nil, nil, ErrNativeGREConflict
		}
		switch o.phase {
		case Prepared:
			if snapshot.capsule.State != nftStaged || snapshot.lease {
				return nil, nil, ErrNativeGREConflict
			}
		case Active:
			if snapshot.capsule.State != nftOpened || !snapshot.lease || snapshot.capsule.IfIndex != o.index || !f.now().Before(snapshot.capsule.Cutoff) {
				return nil, nil, ErrNativeGREConflict
			}
		default:
			return nil, nil, ErrNativeGREConflict
		}
		// FenceClosed already reserves the translated address in the staged
		// plan. A reservation says nothing about permission to forward.
		if plan.Side == ExitSide {
			for _, p := range plan.Policies {
				parts[i+1] = append(parts[i+1], p.SNAT)
			}
		}
	}
	return parts, spent, nil
}

// Unknown actions, dynamic translations and masquerade cannot be expressed
// as exact IPv4 claims. Abort the snapshot instead of guessing a free IP.
func ruleSNAT(raw json.RawMessage) ([]netip.Addr, error) {
	var rule struct {
		Family string                       `json:"family"`
		Table  string                       `json:"table"`
		Chain  string                       `json:"chain"`
		Expr   []map[string]json.RawMessage `json:"expr"`
	}
	if json.Unmarshal(raw, &rule) != nil || rule.Table == "" || rule.Chain == "" || len(rule.Expr) == 0 {
		return nil, ErrNFTFence
	}
	switch rule.Family {
	case "ip6":
		return nil, nil
	case "ip", "inet", "bridge", "netdev", "arp":
	default:
		return nil, ErrNFTFence
	}
	var addresses []netip.Addr
	for _, expr := range rule.Expr {
		if len(expr) != 1 {
			return nil, ErrNFTFence
		}
		for op, value := range expr {
			switch op {
			case "snat":
				fields, ok := inventoryFields(value, "addr")
				if !ok {
					fields, ok = inventoryFields(value, "addr", "family")
					var family string
					if !ok || json.Unmarshal(fields["family"], &family) != nil || family != "ip" {
						return nil, ErrNFTFence
					}
				}
				var addr netip.Addr
				if json.Unmarshal(fields["addr"], &addr) != nil || !nativeGREIPv4(addr) {
					return nil, ErrNFTFence
				}
				addresses = append(addresses, addr)
			case "match", "counter", "accept", "drop", "reject", "jump", "goto", "return", "continue", "limit", "log", "notrack", "dnat", "redirect", "vmap":
			case "mangle":
				if !inventoryMSSClamp(value) {
					return nil, ErrNFTFence
				}
			default:
				return nil, ErrNFTFence
			}
		}
	}
	return addresses, nil
}

// Only the native fence's TCP MSS edit is known not to rewrite the
// packet source. Raw payload offsets and dynamic keys fail closed.
func inventoryMSSClamp(value json.RawMessage) bool {
	edit, ok := inventoryFields(value, "key", "value")
	if !ok {
		return false
	}
	key, ok := inventoryFields(edit["key"], "tcp option")
	if !ok {
		return false
	}
	option, ok := inventoryFields(key["tcp option"], "name", "field")
	var name, field string
	var size uint16
	return ok && json.Unmarshal(option["name"], &name) == nil && name == "maxseg" &&
		json.Unmarshal(option["field"], &field) == nil && field == "size" &&
		json.Unmarshal(edit["value"], &size) == nil && size > 0
}

// encoding/json otherwise silently keeps the last occurrence of a key.
func uniqueNFTKeys(d *json.Decoder, depth int) bool {
	if depth > 64 {
		return false
	}
	token, err := d.Token()
	if err != nil {
		return false
	}
	open, ok := token.(json.Delim)
	if !ok {
		return true
	}
	if open != '{' && open != '[' {
		return false
	}
	seen := map[string]bool{}
	for d.More() {
		if open == '{' {
			key, err := d.Token()
			name, ok := key.(string)
			if err != nil || !ok || seen[name] {
				return false
			}
			seen[name] = true
		}
		if !uniqueNFTKeys(d, depth+1) {
			return false
		}
	}
	closeToken, err := d.Token()
	return err == nil && ((open == '{' && closeToken == json.Delim('}')) || (open == '[' && closeToken == json.Delim(']')))
}
