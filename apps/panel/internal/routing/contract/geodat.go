package contract

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/names"
)

// The v2fly geo files as the panel reads them (geo-dat.ts): the whole file walked,
// every field checked, and the chain's rule-set JSON for one tag, byte for byte
// what the old backend writes, so its sha256 is the one the node reports.

// errGeoDat is a file that is not a geo file of its kind.
var errGeoDat = errors.New("not a valid geo file")

type geoReader struct {
	buf      []byte
	pos, end int
}

func (r *geoReader) done() bool { return r.pos >= r.end }

func (r *geoReader) varint() (uint64, error) {
	var out uint64
	for i := 0; i < 10; i++ {
		if r.pos >= r.end {
			return 0, fmt.Errorf("%w: the file ends inside a number (byte %d)", errGeoDat, r.pos)
		}
		b := r.buf[r.pos]
		r.pos++
		out |= uint64(b&0x7f) << (7 * i)
		if b&0x80 == 0 {
			return out, nil
		}
	}
	return 0, fmt.Errorf("%w: a number longer than ten bytes (byte %d)", errGeoDat, r.pos)
}

func (r *geoReader) key() (field, wire uint64, err error) {
	k, err := r.varint()
	if err != nil {
		return 0, 0, err
	}
	if k/8 == 0 {
		return 0, 0, fmt.Errorf("%w: field number 0", errGeoDat)
	}
	return k / 8, k % 8, nil
}

func (r *geoReader) bytes() (int, int, error) {
	n, err := r.varint()
	if err != nil {
		return 0, 0, err
	}
	start := r.pos
	if n > uint64(r.end-start) {
		return 0, 0, fmt.Errorf("%w: a value of %d bytes runs past the end", errGeoDat, n)
	}
	r.pos = start + int(n)
	return start, r.pos, nil
}

// str is TextDecoder('utf-8', {fatal: true}): invalid UTF-8 refuses, a leading BOM
// is dropped.
func (r *geoReader) str() (string, error) {
	start, end, err := r.bytes()
	if err != nil {
		return "", err
	}
	b := r.buf[start:end]
	if !utf8.Valid(b) {
		return "", fmt.Errorf("%w: a string that is not valid UTF-8", errGeoDat)
	}
	return strings.TrimPrefix(string(b), "\uFEFF"), nil
}

func (r *geoReader) skip(wire uint64) error {
	switch wire {
	case 0:
		_, err := r.varint()
		return err
	case 1, 5:
		n := 8
		if wire == 5 {
			n = 4
		}
		if r.pos+n > r.end {
			return fmt.Errorf("%w: the file ends inside a fixed-size value", errGeoDat)
		}
		r.pos += n
		return nil
	case 2:
		_, _, err := r.bytes()
		return err
	}
	return fmt.Errorf("%w: wire type %d is not one protobuf writes", errGeoDat, wire)
}

func want(what string, got, wire uint64) error {
	if got != wire {
		return fmt.Errorf("%w: %s has wire type %d, expected %d", errGeoDat, what, got, wire)
	}
	return nil
}

type domain struct {
	kind  uint64
	value string
	attrs []string
}

func readDomain(r *geoReader, seen map[string]bool) (domain, error) {
	var d domain
	for !r.done() {
		field, wire, err := r.key()
		if err != nil {
			return d, err
		}
		switch field {
		case 1:
			if err := want("the type of a domain", wire, 0); err != nil {
				return d, err
			}
			if d.kind, err = r.varint(); err != nil {
				return d, err
			}
			if d.kind > 3 {
				return d, fmt.Errorf("%w: domain type %d is none of plain, regex, domain, full", errGeoDat, d.kind)
			}
		case 2:
			if err := want("the value of a domain", wire, 2); err != nil {
				return d, err
			}
			if d.value, err = r.str(); err != nil {
				return d, err
			}
		case 3:
			if err := want("an attribute", wire, 2); err != nil {
				return d, err
			}
			start, end, err := r.bytes()
			if err != nil {
				return d, err
			}
			k, err := readAttribute(&geoReader{buf: r.buf, pos: start, end: end})
			if err != nil {
				return d, err
			}
			d.attrs = append(d.attrs, k)
			if seen != nil && k == names.Lower(k) {
				seen[k] = true
			}
		default:
			if err := r.skip(wire); err != nil {
				return d, err
			}
		}
	}
	if d.value == "" {
		return d, fmt.Errorf("%w: a domain with no value", errGeoDat)
	}
	return d, nil
}

func readAttribute(r *geoReader) (string, error) {
	key := ""
	for !r.done() {
		field, wire, err := r.key()
		if err != nil {
			return "", err
		}
		if field == 1 {
			if err := want("the key of an attribute", wire, 2); err != nil {
				return "", err
			}
			if key, err = r.str(); err != nil {
				return "", err
			}
			continue
		}
		if err := r.skip(wire); err != nil {
			return "", err
		}
	}
	if key == "" {
		return "", fmt.Errorf("%w: an attribute with no key", errGeoDat)
	}
	return key, nil
}

func readCidr(r *geoReader) ([]byte, uint64, error) {
	var ip []byte
	var prefix uint64
	for !r.done() {
		field, wire, err := r.key()
		if err != nil {
			return nil, 0, err
		}
		switch field {
		case 1:
			if err := want("the address of a CIDR", wire, 2); err != nil {
				return nil, 0, err
			}
			start, end, err := r.bytes()
			if err != nil {
				return nil, 0, err
			}
			ip = r.buf[start:end]
			if len(ip) != 4 && len(ip) != 16 {
				return nil, 0, fmt.Errorf("%w: an address of %d bytes is neither IPv4 nor IPv6", errGeoDat, len(ip))
			}
		case 2:
			if err := want("the prefix of a CIDR", wire, 0); err != nil {
				return nil, 0, err
			}
			if prefix, err = r.varint(); err != nil {
				return nil, 0, err
			}
		default:
			if err := r.skip(wire); err != nil {
				return nil, 0, err
			}
		}
	}
	if ip == nil {
		return nil, 0, fmt.Errorf("%w: a CIDR with no address", errGeoDat)
	}
	if prefix > uint64(len(ip))*8 {
		return nil, 0, fmt.Errorf("%w: prefix /%d is longer than the address", errGeoDat, prefix)
	}
	return ip, prefix, nil
}

type rawEntry struct {
	code       string
	codeFirst  bool
	start, end int
	entries    int
	attrs      map[string]bool
}

func readEntry(r *geoReader, kind string, e *rawEntry) error {
	first := true
	for !r.done() {
		field, wire, err := r.key()
		if err != nil {
			return err
		}
		switch {
		case field == 1:
			if err := want("the code of an entry", wire, 2); err != nil {
				return err
			}
			if e.code, err = r.str(); err != nil {
				return err
			}
			e.codeFirst = first
		case field == 2:
			if err := want("an entry's item", wire, 2); err != nil {
				return err
			}
			start, end, err := r.bytes()
			if err != nil {
				return err
			}
			inner := &geoReader{buf: r.buf, pos: start, end: end}
			if kind == "geosite" {
				_, err = readDomain(inner, e.attrs)
			} else {
				_, _, err = readCidr(inner)
			}
			if err != nil {
				return err
			}
			e.entries++
		case field == 3 && kind != "geosite":
			if err := want("reverse_match", wire, 0); err != nil {
				return err
			}
			if _, err := r.varint(); err != nil {
				return err
			}
		default:
			if err := r.skip(wire); err != nil {
				return err
			}
		}
		first = false
	}
	return nil
}

func walk(buf []byte, kind string) ([]rawEntry, error) {
	r := &geoReader{buf: buf, end: len(buf)}
	var out []rawEntry
	for !r.done() {
		field, wire, err := r.key()
		if err != nil {
			return nil, err
		}
		if field != 1 {
			return nil, fmt.Errorf("%w: field %d at the top level, where only entries live", errGeoDat, field)
		}
		if err := want("an entry", wire, 2); err != nil {
			return nil, err
		}
		start, end, err := r.bytes()
		if err != nil {
			return nil, err
		}
		e := rawEntry{start: start, end: end, attrs: map[string]bool{}}
		if err := readEntry(&geoReader{buf: buf, pos: start, end: end}, kind, &e); err != nil {
			return nil, err
		}
		if e.code == "" {
			return nil, fmt.Errorf("%w: an entry with no code", errGeoDat)
		}
		out = append(out, e)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: the file holds no entries", errGeoDat)
	}
	return out, nil
}

// GeoIndex is a parsed file: the tags xray can reach, the first of each.
type GeoIndex struct {
	kind string
	tags []rawEntry
}

// ParseGeoDat reads the whole file as kind, geosite or geoip (parseGeoDat).
func ParseGeoDat(buf []byte, kind string) (*GeoIndex, error) {
	raw, err := walk(buf, kind)
	if err != nil {
		return nil, err
	}
	idx := &GeoIndex{kind: kind}
	seen := map[string]bool{}
	upper := cases.Upper(language.Und)
	for _, e := range raw {
		u := upper.String(e.code)
		if e.code != u || !e.codeFirst || seen[u] {
			continue
		}
		seen[u] = true
		e.code = names.Lower(e.code)
		idx.tags = append(idx.tags, e)
	}
	return idx, nil
}

func (g *GeoIndex) find(name string) (rawEntry, bool) {
	n := names.Lower(name)
	for _, t := range g.tags {
		if t.code == n {
			return t, true
		}
	}
	return rawEntry{}, false
}

// RuleSet is the chain's rule-set JSON for a tag of the file, false when the file has
// no such tag (geositeRuleSet, geoipRuleSet): a geosite tag with its @attributes,
// a geoip one with a leading ! for the complement.
func (g *GeoIndex) RuleSet(buf []byte, tag string) ([]byte, bool, error) {
	if g.kind == "geosite" {
		return g.siteRuleSet(buf, tag)
	}
	return g.ipRuleSet(buf, tag)
}

func (g *GeoIndex) siteRuleSet(buf []byte, tag string) ([]byte, bool, error) {
	parts := strings.Split(tag, "@")
	wanted := make([]string, 0, len(parts)-1)
	for _, a := range parts[1:] {
		wanted = append(wanted, names.Lower(a))
	}
	t, ok := g.find(parts[0])
	if !ok {
		return nil, false, nil
	}
	sets := [4]map[string]bool{{}, {}, {}, {}} // domain, suffix, keyword, regex
	r := &geoReader{buf: buf, pos: t.start, end: t.end}
	for !r.done() {
		field, wire, err := r.key()
		if err != nil {
			return nil, false, err
		}
		if field != 2 {
			if err := r.skip(wire); err != nil {
				return nil, false, err
			}
			continue
		}
		start, end, err := r.bytes()
		if err != nil {
			return nil, false, err
		}
		d, err := readDomain(&geoReader{buf: buf, pos: start, end: end}, nil)
		if err != nil {
			return nil, false, err
		}
		all := true
		for _, a := range wanted {
			all = all && slices.Contains(d.attrs, a)
		}
		if !all {
			continue
		}
		switch d.kind {
		case 0:
			sets[2][d.value] = true
		case 1:
			sets[3][d.value] = true
		case 2:
			if strings.Contains(d.value, ".") {
				sets[0][d.value] = true
			}
			sets[1]["."+d.value] = true
		case 3:
			sets[0][d.value] = true
		}
	}
	var fields []string
	for i, key := range []string{"domain", "domain_suffix", "domain_keyword", "domain_regex"} {
		if len(sets[i]) == 0 {
			continue
		}
		list := make([]string, 0, len(sets[i]))
		for v := range sets[i] {
			list = append(list, v)
		}
		slices.SortFunc(list, compareUTF16)
		fields = append(fields, jsString(key)+":"+jsStrings(list))
	}
	return ruleSetJSON(fields), true, nil
}

func (g *GeoIndex) ipRuleSet(buf []byte, tag string) ([]byte, bool, error) {
	negated := strings.HasPrefix(tag, "!")
	t, ok := g.find(strings.TrimPrefix(tag, "!"))
	if !ok {
		return nil, false, nil
	}
	var cidrs []string
	seen := map[string]bool{}
	r := &geoReader{buf: buf, pos: t.start, end: t.end}
	for !r.done() {
		field, wire, err := r.key()
		if err != nil {
			return nil, false, err
		}
		if field != 2 {
			if err := r.skip(wire); err != nil {
				return nil, false, err
			}
			continue
		}
		start, end, err := r.bytes()
		if err != nil {
			return nil, false, err
		}
		ip, prefix, err := readCidr(&geoReader{buf: buf, pos: start, end: end})
		if err != nil {
			return nil, false, err
		}
		c := formatIP(ip) + "/" + strconv.FormatUint(prefix, 10)
		if !seen[c] {
			seen[c] = true
			cidrs = append(cidrs, c)
		}
	}
	if negated && len(cidrs) == 0 {
		return []byte(`{"version":2,"rules":[{"ip_cidr":["0.0.0.0/0","::/0"]}]}`), true, nil
	}
	var fields []string
	if len(cidrs) > 0 {
		fields = append(fields, `"ip_cidr":`+jsStrings(cidrs))
	}
	if negated && len(fields) > 0 {
		fields = append(fields, `"invert":true`)
	}
	return ruleSetJSON(fields), true, nil
}

// ruleSetJSON is JSON.stringify of {version: 2, rules}: a rule with no conditions is
// never written, an empty one matches nothing.
func ruleSetJSON(fields []string) []byte {
	if len(fields) == 0 {
		return []byte(`{"version":2,"rules":[]}`)
	}
	return []byte(`{"version":2,"rules":[{` + strings.Join(fields, ",") + `}]}`)
}

// compareUTF16 is Array.prototype.sort's default order: by UTF-16 code units.
func compareUTF16(a, b string) int {
	x, y := utf16.Encode([]rune(a)), utf16.Encode([]rune(b))
	return slices.Compare(x, y)
}

// jsString is JSON.stringify of a string: only the quote, the backslash and the
// control characters are escaped, U+2028 and U+2029 are not.
func jsString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func jsStrings(list []string) string {
	parts := make([]string, 0, len(list))
	for _, s := range list {
		parts = append(parts, jsString(s))
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// formatIP is a dotted quad, or RFC 5952 for IPv6: the longest run of two or more
// zero groups becomes ::, the first on a tie (formatIp).
func formatIP(ip []byte) string {
	if len(ip) == 4 {
		return fmt.Sprintf("%d.%d.%d.%d", ip[0], ip[1], ip[2], ip[3])
	}
	groups := make([]uint16, 8)
	for i := range groups {
		groups[i] = uint16(ip[2*i])<<8 | uint16(ip[2*i+1])
	}
	bestStart, bestLen := -1, 0
	for i := 0; i < 8; {
		if groups[i] != 0 {
			i++
			continue
		}
		j := i
		for j < 8 && groups[j] == 0 {
			j++
		}
		if j-i > bestLen {
			bestStart, bestLen = i, j-i
		}
		i = j
	}
	hex := func(g []uint16) string {
		parts := make([]string, 0, len(g))
		for _, x := range g {
			parts = append(parts, strconv.FormatUint(uint64(x), 16))
		}
		return strings.Join(parts, ":")
	}
	if bestLen < 2 {
		return hex(groups)
	}
	return hex(groups[:bestStart]) + "::" + hex(groups[bestStart+bestLen:])
}
