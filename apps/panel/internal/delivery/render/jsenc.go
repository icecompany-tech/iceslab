// Package render turns subscription endpoints into what a client reads: share links,
// the plain list, and (next) the config formats. Every byte equals the old backend's
// (C1, slice 2): its builders are the vectors in testdata/, made by those builders.
package render

import "strings"

const upperHex = "0123456789ABCDEF"

// EncodeURIComponent is JavaScript's: UTF-8 bytes, all but A-Z a-z 0-9 - _ . ! ~ * ' ( )
// escaped as %XX upper case.
func EncodeURIComponent(s string) string {
	return escape(s, func(c byte) bool {
		return isAlnum(c) || strings.IndexByte("-_.!~*'()", c) >= 0
	}, false)
}

// formEncode is URLSearchParams' serializer (application/x-www-form-urlencoded):
// A-Z a-z 0-9 * - . _ stay, a space becomes +, the rest %XX upper case. Not Go's
// url.QueryEscape, which keeps ~ and escapes *.
func formEncode(s string) string {
	return escape(s, func(c byte) bool {
		return isAlnum(c) || strings.IndexByte("*-._", c) >= 0
	}, true)
}

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func escape(s string, keep func(byte) bool, spaceAsPlus bool) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case keep(c):
			b.WriteByte(c)
		case c == ' ' && spaceAsPlus:
			b.WriteByte('+')
		default:
			b.WriteByte('%')
			b.WriteByte(upperHex[c>>4])
			b.WriteByte(upperHex[c&15])
		}
	}
	return b.String()
}

// params is URLSearchParams as the builders use it: keys in insertion order, set
// replacing a key in place.
type params struct {
	keys   []string
	values map[string]string
}

func newParams(pairs ...string) *params {
	p := &params{values: map[string]string{}}
	for i := 0; i+1 < len(pairs); i += 2 {
		p.set(pairs[i], pairs[i+1])
	}
	return p
}

func (p *params) set(key, value string) {
	if _, ok := p.values[key]; !ok {
		p.keys = append(p.keys, key)
	}
	p.values[key] = value
}

func (p *params) String() string {
	parts := make([]string, 0, len(p.keys))
	for _, k := range p.keys {
		parts = append(parts, formEncode(k)+"="+formEncode(p.values[k]))
	}
	return strings.Join(parts, "&")
}
