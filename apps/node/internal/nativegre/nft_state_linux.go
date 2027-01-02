package nativegre

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
)

type nftStage uint8

const (
	nftStaged nftStage = iota + 1
	nftOpened
	nftSpent
)

// The capsule allows recovery with a lost journal. It describes only the
// owned selector guards and never acts as permission to restore traffic.
type nftCapsule struct {
	Plan    FencePlan
	State   nftStage
	IfIndex int
	Cutoff  time.Time
}

type nftSnapshot struct {
	name    string
	handle  uint64
	capsule nftCapsule
	lease   bool
}

type nftTable struct {
	Family  string
	Name    string
	Handle  uint64
	Comment string
	Flags   json.RawMessage `json:"flags,omitempty"`
}

type nftChain struct {
	Family, Table, Name, Type, Hook, Policy, Comment string
	Priority                                         int `json:"prio"`
}

type nftRuleRow struct {
	Family, Table, Chain, Comment string
	Expr                          []nftExpr
}

type nftSetRow struct {
	Family, Table, Name, Type string
	Flags                     []string
	Elem                      []struct {
		Element struct {
			Value   any  `json:"val"`
			Timeout *int `json:"timeout"`
			Expires *int `json:"expires"`
		} `json:"elem"`
	}
}

func nftRows(body []byte) ([]map[string]json.RawMessage, error) {
	var document struct {
		Rows []map[string]json.RawMessage `json:"nftables"`
	}
	if len(body) > maxNFTOutput || json.Unmarshal(body, &document) != nil || document.Rows == nil {
		return nil, ErrNFTFence
	}
	return document.Rows, nil
}

func (f *LinuxNFTFence) tables(ctx context.Context) ([]nftTable, error) {
	body, err := f.driver.Tables(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := nftRows(body)
	if err != nil {
		return nil, err
	}
	var tables []nftTable
	seen := map[string]bool{}
	for _, row := range rows {
		if len(row) != 1 {
			return nil, ErrNFTFence
		}
		if _, meta := row["metainfo"]; meta {
			continue
		}
		var table nftTable
		if err := json.Unmarshal(row["table"], &table); err != nil || table.Name == "" || table.Family == "" {
			return nil, ErrNFTFence
		}
		key := table.Family + "/" + table.Name
		if seen[key] {
			return nil, ErrNFTFence
		}
		seen[key] = true
		if strings.HasPrefix(table.Name, f.tablePrefix()) {
			tables = append(tables, table)
		}
	}
	slices.SortFunc(tables, func(a, b nftTable) int { return strings.Compare(a.Name, b.Name) })
	return tables, nil
}

func (f *LinuxNFTFence) inventory(ctx context.Context) ([]nftSnapshot, error) {
	tables, err := f.tables(ctx)
	if err != nil {
		return nil, err
	}
	var result []nftSnapshot
	var failures []error
	for _, table := range tables {
		current, err := f.readTable(ctx, table)
		if err != nil {
			failures = append(failures, err)
		} else {
			result = append(result, current)
		}
	}
	return result, errors.Join(failures...)
}

func (f *LinuxNFTFence) lookup(ctx context.Context, slot Slot) (nftSnapshot, error) {
	if !f.id.contains(slot) {
		return nftSnapshot{}, ErrNativeGREInvalid
	}
	tables, err := f.tables(ctx)
	if err != nil {
		return nftSnapshot{}, err
	}
	name := f.tableName(slot.LinkID)
	var current nftSnapshot
	for _, table := range tables {
		if table.Name != name {
			continue
		}
		if current.handle != 0 {
			return nftSnapshot{}, ErrNativeGREConflict
		}
		current, err = f.readTable(ctx, table)
		if err != nil {
			return nftSnapshot{}, err
		}
	}
	return current, nil
}

const nftChunkLen = 112

func nftChunkName(index int) string { return fmt.Sprintf("meta%03d", index) }

func nftRuleTag(index int) string { return fmt.Sprintf("ng1-%03d", index) }

func encodeNFTCapsule(cap nftCapsule) (string, error) {
	body, err := json.Marshal(cap)
	if err != nil {
		return "", ErrNFTFence
	}
	return base64.RawURLEncoding.EncodeToString(body), nil
}

func (f *LinuxNFTFence) decodeCapsule(table string, parts map[string]string) (nftCapsule, error) {
	var cap nftCapsule
	var encoded strings.Builder
	if len(parts) == 0 || len(parts) > 512 {
		return cap, ErrNativeGREConflict
	}
	for i := range len(parts) {
		part := parts[nftChunkName(i)]
		if part == "" || len(part) > nftChunkLen || i < len(parts)-1 && len(part) != nftChunkLen {
			return cap, ErrNativeGREConflict
		}
		encoded.WriteString(part)
	}
	body, err := base64.RawURLEncoding.Strict().DecodeString(encoded.String())
	if err != nil || json.Unmarshal(body, &cap) != nil || f.tableName(cap.Plan.Owner.LinkID) != table || !f.validPlan(cap.Plan) {
		return cap, ErrNativeGREConflict
	}
	canonical, err := encodeNFTCapsule(cap)
	if err != nil || encoded.String() != canonical {
		return cap, ErrNativeGREConflict
	}
	switch cap.State {
	case nftStaged, nftSpent:
		if cap.IfIndex == 0 && cap.Cutoff.IsZero() {
			return cap, nil
		}
	case nftOpened:
		if cap.IfIndex > 0 && cap.Cutoff.Equal(cap.Plan.ValidUntil.Truncate(time.Second)) {
			return cap, nil
		}
	}
	return cap, ErrNativeGREConflict
}

type nftTableContents struct {
	table nftTable
	hooks map[string]nftChain
	parts map[string]string
	rules map[string][]nftRuleRow
	lease *nftSetRow
}

func nftContents(rows []map[string]json.RawMessage, name string) (nftTableContents, error) {
	out := nftTableContents{
		hooks: make(map[string]nftChain), parts: make(map[string]string), rules: make(map[string][]nftRuleRow),
	}
	for _, row := range rows {
		if len(row) != 1 {
			return out, ErrNFTFence
		}
		for kind, raw := range row {
			switch kind {
			case "metainfo":
			case "table":
				if out.table.Name != "" || json.Unmarshal(raw, &out.table) != nil || out.table.Name != name ||
					out.table.Family != "inet" || out.table.Handle == 0 || len(out.table.Flags) != 0 {
					return out, ErrNativeGREConflict
				}
			case "chain":
				var chain nftChain
				if json.Unmarshal(raw, &chain) != nil || chain.Table != name || chain.Family != "inet" || chain.Name == "" {
					return out, ErrNativeGREConflict
				}
				if _, exists := out.hooks[chain.Name]; exists || out.parts[chain.Name] != "" {
					return out, ErrNativeGREConflict
				}
				if chain.Type == "" && chain.Hook == "" && chain.Policy == "" && chain.Comment != "" {
					out.parts[chain.Name] = chain.Comment
				} else {
					out.hooks[chain.Name] = chain
				}
			case "rule":
				var rule nftRuleRow
				if json.Unmarshal(raw, &rule) != nil || rule.Table != name || rule.Family != "inet" || len(rule.Expr) == 0 {
					return out, ErrNativeGREConflict
				}
				out.rules[rule.Chain] = append(out.rules[rule.Chain], rule)
			case "set":
				var set nftSetRow
				if out.lease != nil || json.Unmarshal(raw, &set) != nil || set.Table != name || set.Family != "inet" ||
					set.Name != "lease" || set.Type != "iface_index" || !slices.Equal(set.Flags, []string{"timeout"}) {
					return out, ErrNativeGREConflict
				}
				out.lease = &set
			default:
				return out, ErrNativeGREConflict
			}
		}
	}
	return out, nil
}

func (f *LinuxNFTFence) readTable(ctx context.Context, ref nftTable) (nftSnapshot, error) {
	name := ref.Name
	suffix := strings.TrimPrefix(name, f.tablePrefix())
	if ref.Family != "inet" || !canonicalNFTHex(suffix, 16) {
		return nftSnapshot{}, ErrNativeGREConflict
	}
	body, err := f.driver.Table(ctx, name)
	if err != nil {
		return nftSnapshot{}, err
	}
	rows, err := nftRows(body)
	if err != nil {
		return nftSnapshot{}, err
	}
	return f.verifyTableRows(ctx, ref, rows)
}

func (f *LinuxNFTFence) verifyTableRows(ctx context.Context, ref nftTable, rows []map[string]json.RawMessage) (nftSnapshot, error) {
	name := ref.Name
	current, err := nftContents(rows, name)
	if err != nil {
		return nftSnapshot{}, fmt.Errorf("%w: nftables table objects", err)
	}
	if current.table.Comment != f.tableMarker() || ref.Handle != 0 && ref.Handle != current.table.Handle {
		return nftSnapshot{}, fmt.Errorf("%w: nftables table identity", ErrNativeGREConflict)
	}
	cap, err := f.decodeCapsule(name, current.parts)
	if err != nil {
		return nftSnapshot{}, fmt.Errorf("%w: nftables metadata", err)
	}
	if err := f.checkRules(ctx, current, cap); err != nil {
		return nftSnapshot{}, err
	}
	lease, err := f.checkLease(ctx, current.lease, cap)
	if err != nil {
		return nftSnapshot{}, err
	}
	return nftSnapshot{name: name, handle: current.table.Handle, capsule: cap, lease: lease}, nil
}

func (f *LinuxNFTFence) checkRules(ctx context.Context, current nftTableContents, cap nftCapsule) error {
	hooks := nftHooks(cap.Plan.Side)
	if len(current.hooks) != len(hooks) {
		return fmt.Errorf("%w: nftables base chain count", ErrNativeGREConflict)
	}
	for _, hook := range hooks {
		actual := current.hooks[hook.name]
		if actual.Type != hook.kind || actual.Hook != hook.hook || actual.Priority != hook.priority ||
			actual.Policy != "accept" || actual.Comment != "" {
			return fmt.Errorf("%w: nftables base chain %s", ErrNativeGREConflict, hook.name)
		}
	}
	for i, rule := range nftFenceRules(cap.Plan, cap.Cutoff) {
		actual := current.rules[rule.chain]
		if len(actual) == 0 || actual[0].Comment != nftRuleTag(i) || !f.sameRule(ctx, actual[0].Expr, rule.terms) {
			return fmt.Errorf("%w: nftables rule %s in %s", ErrNativeGREConflict, nftRuleTag(i), rule.chain)
		}
		current.rules[rule.chain] = actual[1:]
	}
	for _, remaining := range current.rules {
		if len(remaining) != 0 {
			return ErrNativeGREConflict
		}
	}
	return nil
}

func (f *LinuxNFTFence) sameRule(ctx context.Context, actual []nftExpr, wanted []nftTerm) bool {
	if len(actual) != len(wanted) {
		return false
	}
	for i, term := range wanted {
		left := actual[i]
		if match, ok := left["match"].(map[string]any); ok {
			// nft prints interface indices as names when the link still exists.
			key, _ := term.expr["match"].(nftExpr)
			meta, _ := key["left"].(nftExpr)
			field, _ := meta["meta"].(nftExpr)
			expected, _ := key["right"].(string)
			if (field["key"] == "iif" || field["key"] == "oif") && expected != "@lease" {
				value, ok := match["right"].(string)
				if !ok {
					return false
				}
				index, err := f.driver.InterfaceIndex(ctx, value)
				if err != nil {
					return false
				}
				match["right"] = strconv.Itoa(index)
			}
		}
		got, _ := json.Marshal(left)
		want, _ := json.Marshal(term.expr)
		if !bytes.Equal(got, want) {
			return false
		}
	}
	return true
}

func (f *LinuxNFTFence) checkLease(ctx context.Context, set *nftSetRow, cap nftCapsule) (bool, error) {
	if cap.State != nftOpened {
		if set != nil {
			return false, ErrNativeGREConflict
		}
		return false, nil
	}
	if set == nil || len(set.Elem) > 1 {
		return false, ErrNativeGREConflict
	}
	if len(set.Elem) == 0 {
		return false, nil
	}
	element := set.Elem[0].Element
	if element.Timeout == nil || element.Expires == nil || *element.Timeout < 0 ||
		*element.Expires < 0 || *element.Timeout > int(NativeGRELifetime/time.Second) || *element.Expires > *element.Timeout {
		return false, ErrNativeGREConflict
	}
	index, err := f.driver.InterfaceIndex(ctx, fmt.Sprint(element.Value))
	if err != nil || index != cap.IfIndex {
		return false, ErrNativeGREConflict
	}
	return true, nil
}

func (f *LinuxNFTFence) replace(ctx context.Context, prior uint64, cap nftCapsule, milliseconds int64) error {
	name := f.tableName(cap.Plan.Owner.LinkID)
	encoded, err := encodeNFTCapsule(cap)
	if err != nil {
		return err
	}
	var batch strings.Builder
	// The handle binds removal to the actual previously verified object.
	// Exclusive create forces the entire kernel transaction to fail on a
	// different table under the same name.
	if prior != 0 {
		fmt.Fprintf(&batch, "delete table inet handle %d\n", prior)
	}
	fmt.Fprintf(&batch, "create table inet %s { comment %q; }\n", name, f.tableMarker())
	for i := 0; len(encoded) > 0; i++ {
		size := min(nftChunkLen, len(encoded))
		fmt.Fprintf(&batch, "add chain inet %s %s { comment %q; }\n", name, nftChunkName(i), encoded[:size])
		encoded = encoded[size:]
	}
	for _, hook := range nftHooks(cap.Plan.Side) {
		fmt.Fprintf(&batch, "add chain inet %s %s { type %s hook %s priority %d; policy accept; }\n",
			name, hook.name, hook.kind, hook.hook, hook.priority)
	}
	if cap.State == nftOpened {
		fmt.Fprintf(&batch, "add set inet %s lease { type iface_index; flags timeout; }\n", name)
		fmt.Fprintf(&batch, "add element inet %s lease { %d timeout %dms }\n", name, cap.IfIndex, milliseconds)
	}
	for i, rule := range nftFenceRules(cap.Plan, cap.Cutoff) {
		batch.WriteString(rule.line(name, nftRuleTag(i)))
	}
	// The transaction may reach the kernel even if the reply is lost.
	// Never rely on an earlier receipt after attempting a replacement.
	delete(f.receipts, cap.Plan.Owner.Slot)
	if err := f.driver.Apply(ctx, []byte(batch.String())); err != nil {
		return err
	}
	current, err := f.readTable(ctx, nftTable{Name: name, Family: "inet"})
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(current.capsule, cap) || cap.State == nftOpened && !current.lease {
		return ErrNativeGREConflict
	}
	if cap.State != nftSpent {
		if f.receipts == nil {
			f.receipts = make(map[Slot]nftSnapshot)
		}
		f.receipts[cap.Plan.Owner.Slot] = current
	}
	return nil
}
