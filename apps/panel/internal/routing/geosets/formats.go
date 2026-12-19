package geosets

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"unicode/utf8"

	mmdb "github.com/oschwald/maxminddb-golang"
)

const fileLimit = 64 << 20

func field(dst []byte, key byte, body []byte) []byte {
	dst = append(dst, key)
	dst = binary.AppendUvarint(dst, uint64(len(body)))
	return append(dst, body...)
}
func cidrItem(ip []byte, prefix int) []byte { return append(field(nil, 10, ip), 16, byte(prefix)) }
func ruleDat(raw []byte, kind, name string) ([]byte, error) {
	type ruleDoc struct {
		Version int              `json:"version"`
		Rules   []map[string]any `json:"rules"`
	}
	var d ruleDoc
	if !utf8.Valid(raw) || json.Unmarshal(raw, &d) != nil || d.Rules == nil {
		return nil, errors.New(`not a sing-box rule-set: no "rules" list`)
	}
	if d.Version < 1 || d.Version > 3 {
		return nil, fmt.Errorf("rule-set version %d is none of 1, 2, 3", d.Version)
	}
	f := map[string][]string{}
	for i, r := range d.Rules {
		if r == nil {
			return nil, fmt.Errorf("rule %d is not an object", i)
		}
		for _, k := range slices.Sorted(maps.Keys(r)) {
			v := r[k]
			switch k {
			case "type":
				if v != "default" {
					return nil, fmt.Errorf("rule %d is a %v rule, which a v2fly list cannot carry", i, v)
				}
				continue
			case "invert":
				if v == true {
					return nil, fmt.Errorf("rule %d is inverted, which a v2fly list cannot carry", i)
				}
				continue
			case "domain", "domain_suffix", "domain_keyword", "domain_regex", "ip_cidr":
			default:
				return nil, fmt.Errorf("rule %d matches on %q, which a v2fly list cannot carry", i, k)
			}
			values, ok := v.([]any)
			if !ok {
				values = []any{v}
			}
			for _, item := range values {
				s, ok := item.(string)
				if !ok || s == "" {
					return nil, fmt.Errorf("rule %d: %q holds a value that is not a string", i, k)
				}
				f[k] = append(f[k], s)
			}
		}
	}
	entry := field(nil, 10, []byte(strings.ToUpper(name)))
	n := 0
	if kind == "geoip" {
		for _, s := range f["ip_cidr"] {
			p, e := netip.ParsePrefix(s)
			if e != nil {
				a, err := netip.ParseAddr(s)
				if err != nil || a.Zone() != "" {
					return nil, fmt.Errorf("%q is not an address or a network", s)
				}
				p = netip.PrefixFrom(a, a.BitLen())
			}
			entry = field(entry, 18, cidrItem(p.Addr().AsSlice(), p.Bits()))
			n++
		}
		if n == 0 {
			return nil, errors.New("the rule-set has no ip_cidr, and the set is geoip")
		}
	} else {
		for i, k := range []string{"domain", "domain_suffix", "domain_keyword", "domain_regex"} {
			for _, s := range f[k] {
				if i == 1 {
					s = strings.TrimPrefix(s, ".")
				}
				if s == "" {
					continue
				}
				entry = field(entry, 18, field([]byte{8, []byte{3, 2, 0, 1}[i]}, 18, []byte(s)))
				n++
			}
		}
		if n == 0 {
			return nil, errors.New("the rule-set has no domain rules, and the set is geosite")
		}
	}
	return field(nil, 10, entry), nil
}

func mmDat(raw []byte, kind string) ([]byte, error) {
	if kind != "geoip" {
		return nil, errors.New("this is a MaxMind database, which is a geoip list, and the set is geosite")
	}
	db, e := mmdb.FromBytes(raw)
	if e != nil {
		return nil, errors.New("not a readable MaxMind database")
	}
	defer func() { _ = db.Close() }()
	count := uint64(db.Metadata.NodeCount)
	bits, octets := 128, 16
	if db.Metadata.IPVersion == 4 {
		bits, octets = 32, 4
	}
	width := int(db.Metadata.RecordSize) / 4
	if (width != 6 && width != 7 && width != 8) || count == 0 || count > uint64(len(raw))/uint64(width) {
		return nil, errors.New("invalid MaxMind search tree")
	}
	child := func(n uint64, right bool) uint64 {
		b := raw[int(n)*width:][:width]
		u24 := func(x []byte) uint64 { return uint64(x[0])<<16 | uint64(x[1])<<8 | uint64(x[2]) }
		switch width {
		case 6:
			if right {
				return u24(b[3:])
			}
			return u24(b)
		case 7:
			if right {
				return uint64(b[3]&15)<<24 | u24(b[4:])
			}
			return uint64(b[3]>>4)<<24 | u24(b)
		default:
			if right {
				return uint64(binary.BigEndian.Uint32(b[4:]))
			}
			return uint64(binary.BigEndian.Uint32(b))
		}
	}
	type step struct {
		node  uint64
		depth int
		a     [16]byte
	}
	stack := []step{{}}
	groups := map[string][]byte{}
	cache := map[uint64]string{}
	used := 0
	var visited uint64
	for len(stack) > 0 {
		s := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		visited++
		if visited > 2*count+1 {
			return nil, errors.New("the MaxMind search tree loops")
		}
		for _, right := range []bool{false, true} {
			a := s.a
			if right {
				a[s.depth/8] |= 1 << (7 - s.depth%8)
			}
			d := s.depth + 1
			if bits == 128 && ((d == 16 && a[0] == 32 && a[1] == 2) || (d == 96 && a == [16]byte{10: 255, 11: 255})) {
				continue
			}
			rec := child(s.node, right)
			if rec < count {
				if d >= bits {
					return nil, errors.New("the MaxMind search tree is deeper than an address")
				}
				stack = append(stack, step{rec, d, a})
				continue
			}
			if rec == count {
				continue
			}
			iso, ok := cache[rec]
			if !ok {
				if rec < count+16 || rec-count-16 >= uint64(len(raw)) {
					return nil, errors.New("invalid MaxMind data pointer")
				}
				var r struct {
					Country struct {
						ISO *string `maxminddb:"iso_code"`
					} `maxminddb:"country"`
					Registered struct {
						ISO *string `maxminddb:"iso_code"`
					} `maxminddb:"registered_country"`
				}
				if db.Decode(uintptr(rec-count-16), &r) != nil {
					return nil, errors.New("a data record of the MaxMind database cannot be read")
				}
				v := r.Country.ISO
				if v == nil {
					v = r.Registered.ISO
				}
				if v != nil {
					iso = strings.ToUpper(*v)
				}
				cache[rec] = iso
			}
			if iso == "" {
				continue
			}
			ip := a[:octets]
			if bits == 128 && d >= 96 && bytes.Equal(a[:12], make([]byte, 12)) {
				ip = a[12:]
				d -= 96
			}
			item := field(nil, 18, cidrItem(ip, d))
			used += len(item)
			if used > fileLimit {
				return nil, errors.New("converted MaxMind database exceeds the file limit")
			}
			groups[iso] = append(groups[iso], item...)
		}
	}
	if len(groups) == 0 {
		return nil, errors.New("the MaxMind database names no country for any network")
	}
	var out []byte
	for _, iso := range slices.Sorted(maps.Keys(groups)) {
		entry := append(field(nil, 10, []byte(iso)), groups[iso]...)
		out = field(out, 10, entry)
	}
	return out, nil
}

func toDat(raw []byte, kind, name string) ([]byte, string, error) {
	if bytes.Contains(raw[max(0, len(raw)-(128<<10)):], []byte("\xab\xcd\xefMaxMind.com")) {
		b, e := mmDat(raw, kind)
		return b, "mmdb", e
	}
	trim := bytes.TrimLeft(raw, " \t\r\n")
	if len(trim) > 0 && trim[0] == '{' && (raw[0] != 10 || json.Valid(raw)) {
		b, e := ruleDat(raw, kind, name)
		return b, "rule-set-json", e
	}
	return raw, "dat", nil
}
