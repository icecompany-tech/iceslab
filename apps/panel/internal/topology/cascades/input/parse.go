// Package input parses the operator-facing cascade payload. It intentionally
// stops before database/topology checks; those belong to the topology owner.
package input

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	MaxPath         = 5
	MaxPositions    = MaxPath - 1
	MaxHops         = 5
	MaxDirectionTag = 255
	MaxLinks        = 64
	MinGREMTU       = 1280
	MaxGREMTU       = 1476
	DefaultGREMTU   = 1400
)

func EntryProtocols() []string {
	return []string{"xray", "hysteria", "amneziawg", "naive", "shadowsocks", "mtproto", "mieru"}
}
func LinkProtocols() []string { return []string{"vless", "shadowsocks", "hy2", "tuic", "xray"} }
func Congestions() []string   { return []string{"bbr", "cubic", "new_reno"} }
func Underlays() []string     { return []string{"direct", "awg", "gre"} }

type Issue struct {
	Code     string `json:"code"`
	Message  string `json:"message"`
	Path     []any  `json:"path"`
	Expected string `json:"expected,omitempty"`
}
type ValidationError struct{ Issues []Issue }

func (e *ValidationError) Error() string { return "Invalid input" }

type LinkParams struct {
	Congestion *string `json:"congestion,omitempty"`
	Underlay   *string `json:"underlay,omitempty"`
	GREMTU     *int    `json:"greMtu,omitempty"`
}
type Hop struct {
	NodeID        uuid.UUID `json:"nodeId"`
	Position      int       `json:"position"`
	EntryProtocol *string   `json:"entryProtocol,omitempty"`
	LinkProtocol  *string   `json:"linkProtocol,omitempty"`
}
type Position struct {
	NodeIDs       []uuid.UUID `json:"nodeIds"`
	Position      int         `json:"position"`
	EntryProtocol *string     `json:"entryProtocol,omitempty"`
	LinkProtocol  *string     `json:"linkProtocol,omitempty"`
	LinkParams    *LinkParams `json:"linkParams"`
	LinkParamsSet bool        `json:"-"`
}
type Direction struct {
	ID            *uuid.UUID  `json:"id,omitempty"`
	CountryCode   *string     `json:"countryCode,omitempty"`
	NodeIDs       []uuid.UUID `json:"nodeIds,omitempty"`
	OutboundID    *uuid.UUID  `json:"outboundId,omitempty"`
	LinkProtocol  *string     `json:"linkProtocol,omitempty"`
	LinkParams    *LinkParams `json:"linkParams"`
	LinkParamsSet bool        `json:"-"`
}

type Create struct {
	Name            string      `json:"name"`
	Enabled         bool        `json:"enabled"`
	Mode            string      `json:"mode"`
	HideHopsFromSub bool        `json:"hideHopsFromSub"`
	AutoProfile     bool        `json:"autoProfile"`
	EntryPolicyID   *uuid.UUID  `json:"entryPolicyId,omitempty"`
	Hops            []Hop       `json:"hops,omitempty"`
	Positions       []Position  `json:"positions,omitempty"`
	Directions      []Direction `json:"directions,omitempty"`
}
type Update struct {
	Create
	ConfirmEntryChange bool `json:"confirmEntryChange,omitempty"`
	EnabledSet         bool `json:"-"`
	ModeSet            bool `json:"-"`
	HideHopsFromSubSet bool `json:"-"`
	AutoProfileSet     bool `json:"-"`
	EntryPolicySet     bool `json:"-"`
	HopsSet            bool `json:"-"`
	PositionsSet       bool `json:"-"`
	DirectionsSet      bool `json:"-"`
}

func add(es *[]Issue, path []any, code, msg string) {
	*es = append(*es, Issue{Code: code, Message: msg, Path: path})
}
func rawObject(body []byte) (map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("decode cascade object: %w", err)
	}
	if m == nil {
		return nil, fmt.Errorf("object required")
	}
	return m, nil
}

func boolean(es *[]Issue, m map[string]json.RawMessage, key string, fallback bool) bool {
	raw, present := m[key]
	if !present {
		return fallback
	}
	// rawObject has already validated each value as JSON.
	var received string
	switch raw[0] {
	case 't':
		return true
	case 'f':
		return false
	case 'n':
		received = "null"
	case '"':
		received = "string"
	case '[':
		received = "array"
	case '{':
		received = "object"
	default:
		received = "number"
	}
	*es = append(*es, Issue{
		Code: "invalid_type", Expected: "boolean", Path: []any{key},
		Message: "Invalid input: expected boolean, received " + received,
	})
	return fallback
}
func str(es *[]Issue, raw json.RawMessage, path []any, allowed []string) *string {
	var v string
	if json.Unmarshal(raw, &v) != nil {
		add(es, path, "invalid_type", "Invalid input: expected string")
		return nil
	}
	if allowed != nil {
		if !slices.Contains(allowed, v) {
			add(es, path, "invalid_value", "Invalid option")
			return nil
		}
	}
	return &v
}
func uuidVal(es *[]Issue, raw json.RawMessage, path []any) *uuid.UUID {
	var v string
	if json.Unmarshal(raw, &v) != nil {
		add(es, path, "invalid_type", "Invalid input: expected UUID")
		return nil
	}
	id, e := uuid.Parse(v)
	if e != nil {
		add(es, path, "invalid_format", "Invalid UUID")
		return nil
	}
	return &id
}
func integer(es *[]Issue, raw json.RawMessage, path []any) (int, bool) {
	var n json.Number
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&n); err != nil {
		add(es, path, "invalid_type", "Invalid input: expected integer")
		return 0, false
	}
	i, err := strconv.ParseInt(n.String(), 10, 32)
	if err != nil || strconv.FormatInt(i, 10) != n.String() {
		add(es, path, "invalid_type", "Invalid input: expected integer")
		return 0, false
	}
	return int(i), true
}
func params(es *[]Issue, raw json.RawMessage, path []any) *LinkParams {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}
	m, e := rawObject(raw)
	if e != nil {
		add(es, path, "invalid_type", "Invalid input: expected object")
		return nil
	}
	p := &LinkParams{}
	for k, v := range m {
		switch k {
		case "congestion":
			p.Congestion = str(es, v, append(path, k), Congestions())
		case "underlay":
			p.Underlay = str(es, v, append(path, k), Underlays())
		case "greMtu":
			mtuPath := append(path, k)
			if len(v) == 0 || v[0] < '0' || v[0] > '9' {
				add(es, mtuPath, "invalid_type", "Invalid input: expected integer")
			} else if mtu, ok := integer(es, v, mtuPath); ok {
				if !ValidGREMTU(mtu) {
					add(es, mtuPath, "invalid_value", "GRE MTU must be between 1280 and 1476")
				} else {
					p.GREMTU = &mtu
				}
			}
		default:
			add(es, append(path, k), "unrecognized_keys", "Unrecognized key")
		}
	}
	if p.GREMTU != nil && (p.Underlay == nil || *p.Underlay != "gre") {
		add(es, append(path, "greMtu"), "invalid_value", "greMtu requires underlay gre")
	}
	return p
}

// ValidGREMTU checks the IPv4 GRE bounds independent of the current path MTU.
func ValidGREMTU(mtu int) bool { return mtu >= MinGREMTU && mtu <= MaxGREMTU }

func ids(es *[]Issue, raw json.RawMessage, path []any) []uuid.UUID {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		add(es, path, "invalid_type", "Invalid input: expected array")
		return nil
	}
	var a []json.RawMessage
	if json.Unmarshal(raw, &a) != nil {
		add(es, path, "invalid_type", "Invalid input: expected array")
		return nil
	}
	out := make([]uuid.UUID, 0, len(a))
	for i, v := range a {
		if id := uuidVal(es, v, append(path, i)); id != nil {
			out = append(out, *id)
		}
	}
	return out
}

func hop(es *[]Issue, raw json.RawMessage, i int) Hop {
	var h Hop
	m, e := rawObject(raw)
	p := []any{"hops", i}
	if e != nil {
		add(es, p, "invalid_type", "Invalid input: expected object")
		return h
	}
	if v, ok := m["nodeId"]; ok {
		if id := uuidVal(es, v, append(p, "nodeId")); id != nil {
			h.NodeID = *id
		}
	} else {
		add(es, append(p, "nodeId"), "invalid_type", "Invalid input: expected UUID")
	}
	if v, ok := m["position"]; ok {
		h.Position, _ = integer(es, v, append(p, "position"))
	} else {
		add(es, append(p, "position"), "invalid_type", "Invalid input: expected integer")
	}
	if v, ok := m["entryProtocol"]; ok {
		h.EntryProtocol = str(es, v, append(p, "entryProtocol"), EntryProtocols())
	}
	if v, ok := m["linkProtocol"]; ok {
		h.LinkProtocol = str(es, v, append(p, "linkProtocol"), LinkProtocols())
	}
	return h
}
func position(es *[]Issue, raw json.RawMessage, i int) Position {
	var p Position
	m, e := rawObject(raw)
	path := []any{"positions", i}
	if e != nil {
		add(es, path, "invalid_type", "Invalid input: expected object")
		return p
	}
	if v, ok := m["nodeIds"]; ok {
		p.NodeIDs = ids(es, v, append(path, "nodeIds"))
		if len(p.NodeIDs) == 0 {
			add(es, append(path, "nodeIds"), "too_small", "Too small: expected array to have >=1 items")
		}
	} else {
		add(es, append(path, "nodeIds"), "invalid_type", "Invalid input: expected array")
	}
	if v, ok := m["position"]; ok {
		p.Position, _ = integer(es, v, append(path, "position"))
	} else {
		add(es, append(path, "position"), "invalid_type", "Invalid input: expected integer")
	}
	if v, ok := m["entryProtocol"]; ok {
		p.EntryProtocol = str(es, v, append(path, "entryProtocol"), EntryProtocols())
	}
	if v, ok := m["linkProtocol"]; ok {
		p.LinkProtocol = str(es, v, append(path, "linkProtocol"), LinkProtocols())
	}
	if v, ok := m["linkParams"]; ok {
		p.LinkParamsSet = true
		p.LinkParams = params(es, v, append(path, "linkParams"))
	}
	return p
}
func direction(es *[]Issue, raw json.RawMessage, i int) Direction {
	var d Direction
	m, e := rawObject(raw)
	path := []any{"directions", i}
	if e != nil {
		add(es, path, "invalid_type", "Invalid input: expected object")
		return d
	}
	if v, ok := m["id"]; ok && !bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
		d.ID = uuidVal(es, v, append(path, "id"))
	}
	if v, ok := m["countryCode"]; ok && !bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
		d.CountryCode = str(es, v, append(path, "countryCode"), nil)
		if d.CountryCode != nil && (utf8.RuneCountInString(*d.CountryCode) != 2) {
			add(es, append(path, "countryCode"), "invalid_length", "Country code must contain two characters")
		}
	}
	if v, ok := m["nodeIds"]; ok && !bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
		d.NodeIDs = ids(es, v, append(path, "nodeIds"))
	}
	if v, ok := m["outboundId"]; ok && !bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
		d.OutboundID = uuidVal(es, v, append(path, "outboundId"))
	}
	if v, ok := m["linkProtocol"]; ok && !bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
		d.LinkProtocol = str(es, v, append(path, "linkProtocol"), LinkProtocols())
	}
	if v, ok := m["linkParams"]; ok {
		d.LinkParamsSet = true
		d.LinkParams = params(es, v, append(path, "linkParams"))
	}
	return d
}

func parse(body []byte, update bool) (Update, error) {
	m, e := rawObject(body)
	if e != nil {
		return Update{}, &ValidationError{Issues: []Issue{{Code: "invalid_json", Message: "Invalid JSON", Path: []any{}}}}
	}
	var es []Issue
	c := Create{Mode: "chain"}
	if v, ok := m["name"]; ok {
		if x := str(&es, v, []any{"name"}, nil); x != nil {
			c.Name = *x
			if utf8.RuneCountInString(c.Name) < 1 || utf8.RuneCountInString(c.Name) > 64 {
				add(&es, []any{"name"}, "invalid_length", "Name length is outside bounds")
			}
		}
	} else if !update {
		add(&es, []any{"name"}, "invalid_type", "Invalid input: expected string")
	}
	c.Enabled = boolean(&es, m, "enabled", true)
	c.HideHopsFromSub = boolean(&es, m, "hideHopsFromSub", true)
	c.AutoProfile = boolean(&es, m, "autoProfile", false)
	if v, ok := m["mode"]; ok {
		if x := str(&es, v, []any{"mode"}, []string{"chain", "balancer"}); x != nil {
			c.Mode = *x
		}
	}
	if v, ok := m["entryPolicyId"]; ok && !bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
		c.EntryPolicyID = uuidVal(&es, v, []any{"entryPolicyId"})
	}
	if v, ok := m["hops"]; ok {
		if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			add(&es, []any{"hops"}, "invalid_type", "Invalid input: expected array")
		} else {
			var a []json.RawMessage
			if json.Unmarshal(v, &a) != nil {
				add(&es, []any{"hops"}, "invalid_type", "Invalid input: expected array")
			} else {
				if len(a) < 2 {
					add(&es, []any{"hops"}, "too_small", "Too small: expected array to have >=2 items")
				}
				if len(a) > MaxHops {
					add(&es, []any{"hops"}, "too_big", "Too big: expected array to have <=5 items")
				}
				for i, x := range a {
					c.Hops = append(c.Hops, hop(&es, x, i))
				}
			}
		}
	}
	if v, ok := m["positions"]; ok {
		if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			add(&es, []any{"positions"}, "invalid_type", "Invalid input: expected array")
		} else {
			var a []json.RawMessage
			if json.Unmarshal(v, &a) != nil {
				add(&es, []any{"positions"}, "invalid_type", "Invalid input: expected array")
			} else {
				if len(a) < 1 {
					add(&es, []any{"positions"}, "too_small", "Too small: expected array to have >=1 items")
				}
				if len(a) > MaxPositions {
					add(&es, []any{"positions"}, "too_big", "Too big: expected array to have <=4 items")
				}
				for i, x := range a {
					c.Positions = append(c.Positions, position(&es, x, i))
				}
			}
		}
	}
	if v, ok := m["directions"]; ok {
		if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			add(&es, []any{"directions"}, "invalid_type", "Invalid input: expected array")
		} else {
			var a []json.RawMessage
			if json.Unmarshal(v, &a) != nil {
				add(&es, []any{"directions"}, "invalid_type", "Invalid input: expected array")
			} else {
				if len(a) < 1 {
					add(&es, []any{"directions"}, "too_small", "Too small: expected array to have >=1 items")
				}
				for i, x := range a {
					c.Directions = append(c.Directions, direction(&es, x, i))
				}
			}
		}
	}
	var confirm bool
	if update {
		confirm = boolean(&es, m, "confirmEntryChange", false)
	}
	if (m["positions"] == nil) != (m["directions"] == nil) {
		add(&es, []any{"positions"}, "custom", "positions and directions must be sent together")
	}
	if !update && m["hops"] == nil && (m["positions"] == nil || m["directions"] == nil) {
		add(&es, []any{"hops"}, "custom", "hops, or positions + directions, is required")
	}
	if len(es) > 0 {
		return Update{}, &ValidationError{Issues: es}
	}
	return Update{
		Create:             c,
		ConfirmEntryChange: confirm,
		EnabledSet:         m["enabled"] != nil,
		ModeSet:            m["mode"] != nil,
		HideHopsFromSubSet: m["hideHopsFromSub"] != nil,
		AutoProfileSet:     m["autoProfile"] != nil,
		EntryPolicySet:     m["entryPolicyId"] != nil,
		HopsSet:            m["hops"] != nil,
		PositionsSet:       m["positions"] != nil,
		DirectionsSet:      m["directions"] != nil,
	}, nil
}

func Parse(body []byte) (Create, error) {
	out, err := parse(body, false)
	return out.Create, err
}

func ParseUpdate(body []byte) (Update, error) { return parse(body, true) }
