package render

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

type frameField struct {
	key   string
	value any
}

// A saved document's property order is observable in the downloaded file.
type frameObject []frameField

func (o frameObject) get(key string) (any, bool) {
	for _, f := range o {
		if f.key == key {
			return f.value, true
		}
	}
	return nil, false
}

func (o frameObject) value(key string) any {
	v, _ := o.get(key)
	return v
}

func (o *frameObject) set(key string, value any) {
	for i := range *o {
		if (*o)[i].key == key {
			(*o)[i].value = value
			return
		}
	}
	*o = append(*o, frameField{key, value})
}

func (o frameObject) without(keys ...string) frameObject {
	out := make(frameObject, 0, len(o))
	for _, field := range o {
		skip := false
		for _, k := range keys {
			if k == field.key {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, field)
		}
	}
	return out
}

var errInvalidFrameJSON = errors.New("invalid JSON configuration template")

func parseFrameObject(body string) (frameObject, error) {
	root, err := parseFrameValue(body)
	if err != nil {
		return nil, err
	}
	obj, ok := root.(frameObject)
	if !ok {
		return nil, errInvalidFrameJSON
	}
	return obj, nil
}

func parseFrameValue(body string) (any, error) {
	p := frameJSONParser{body: body, decoder: json.NewDecoder(strings.NewReader(body))}
	p.decoder.UseNumber()
	root, err := p.value(0)
	if err != nil {
		return nil, err
	}
	if _, err := p.decoder.Token(); err != io.EOF {
		return nil, errInvalidFrameJSON
	}
	return root, nil
}

type frameJSONParser struct {
	body    string
	decoder *json.Decoder
}

func (p *frameJSONParser) token() (any, error) {
	start := p.decoder.InputOffset()
	t, err := p.decoder.Token()
	if err != nil {
		return nil, errInvalidFrameJSON
	}
	// encoding/json maps isolated surrogate escapes to the replacement rune.
	// Keep the original UTF-16 code units so different JS keys stay distinct.
	if s, ok := t.(string); ok && strings.ContainsRune(s, utf8.RuneError) {
		raw := p.body[start:p.decoder.InputOffset()]
		raw = raw[strings.IndexByte(raw, '"'):]
		return frameText(raw), nil
	}
	return t, nil
}

func (p *frameJSONParser) value(depth int) (any, error) {
	if depth > 128 {
		return nil, errors.New("JSON template nesting exceeds limit")
	}
	t, err := p.token()
	if err != nil {
		return nil, err
	}
	switch v := t.(type) {
	case json.Delim:
		var result any
		switch v {
		case '{':
			var obj frameObject
			seen := make(map[string]bool)
			for p.decoder.More() {
				k, err := p.token()
				key, ok := k.(string)
				if err != nil || !ok || seen[key] {
					return nil, errInvalidFrameJSON
				}
				seen[key] = true
				item, err := p.value(depth + 1)
				if err != nil {
					return nil, err
				}
				obj = append(obj, frameField{key, item})
			}
			result = obj
		case '[':
			var items []any
			for p.decoder.More() {
				item, err := p.value(depth + 1)
				if err != nil {
					return nil, err
				}
				items = append(items, item)
			}
			result = items
		default:
			return nil, errInvalidFrameJSON
		}
		if _, err := p.decoder.Token(); err != nil {
			return nil, errInvalidFrameJSON
		}
		return result, nil
	case json.Number:
		// The JS reader rounds to binary64 and JSON.stringify writes ±Infinity as null.
		n, _ := v.Float64()
		return n, nil
	default:
		return t, nil
	}
}

// frameText decodes an already validated quoted JSON string. An isolated
// surrogate is kept in its three-byte WTF-8 spelling until JSON serialization.
func frameText(raw string) string {
	var out strings.Builder
	for i := 1; i < len(raw)-1; i++ {
		if raw[i] != '\\' {
			out.WriteByte(raw[i])
			continue
		}
		i++
		switch raw[i] {
		case 'b':
			out.WriteByte('\b')
		case 'f':
			out.WriteByte('\f')
		case 'n':
			out.WriteByte('\n')
		case 'r':
			out.WriteByte('\r')
		case 't':
			out.WriteByte('\t')
		case 'u':
			v, _ := strconv.ParseUint(raw[i+1:i+5], 16, 16)
			i += 4
			r := rune(v)
			if r >= 0xd800 && r <= 0xdbff && len(raw) > i+6 && raw[i+1:i+3] == `\u` {
				low, _ := strconv.ParseUint(raw[i+3:i+7], 16, 16)
				if low >= 0xdc00 && low <= 0xdfff {
					r = utf16.DecodeRune(r, rune(low))
					i += 6
				}
			}
			if utf16.IsSurrogate(r) {
				out.WriteByte(0xed)
				out.WriteByte(byte(0x80 | ((r >> 6) & 63)))
				out.WriteByte(byte(0x80 | (r & 63)))
			} else {
				out.WriteRune(r)
			}
		default:
			out.WriteByte(raw[i])
		}
	}
	return out.String()
}

// JSON.stringify visits canonical array-index keys first, then other keys in
// insertion order. 4294967295 and numbers with leading zeroes are ordinary keys.
func frameKeyIndex(s string) uint64 {
	if s == "" || len(s) > 10 || s[0] < '0' || s[0] > '9' || (len(s) > 1 && s[0] == '0') {
		return math.MaxUint32
	}
	n, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return math.MaxUint32
	}
	return n
}
