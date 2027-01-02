package render

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

// A group uses the same node names as all its peers. Keep that prefix shared:
// an input full of groups must not allocate a copy of every authorized tag per group.
type frameList [][]any

type frameWriter struct {
	bytes.Buffer
	err error
}

func (w *frameWriter) put(text string) {
	// One tiny frame can reference a large endpoint set many thousands of times.
	const maxOutput = 32 << 20
	if w.err != nil {
		return
	}
	if len(text) > maxOutput-w.Len() {
		w.err = errors.New("rendered JSON configuration exceeds size limit")
		return
	}
	w.WriteString(text)
}

func (w *frameWriter) line(depth int) {
	w.put("\n")
	w.put(strings.Repeat("  ", depth))
}

func (w *frameWriter) quoted(s string) {
	if utf8.ValidString(s) {
		raw, err := httpjson.Marshal(s)
		if err != nil {
			w.err = err
			return
		}
		w.put(string(raw))
		return
	}
	const digits = "0123456789abcdef"
	w.put("\"")
	for len(s) > 0 && w.err == nil {
		i := 0
		for i < len(s) {
			r, n := utf8.DecodeRuneInString(s[i:])
			if r == utf8.RuneError && n == 1 {
				break
			}
			i += n
		}
		raw, err := httpjson.Marshal(s[:i])
		if err != nil {
			w.err = err
			return
		}
		w.put(string(raw[1 : len(raw)-1]))
		s = s[i:]
		if len(s) == 0 {
			break
		}
		if len(s) < 3 || s[0] != 0xed || s[1]&0xe0 != 0xa0 || s[2]&0xc0 != 0x80 {
			w.err = errInvalidFrameJSON
			return
		}
		code := 0xd800 | int(s[1]&0x1f)<<6 | int(s[2]&0x3f)
		w.put(string([]byte{'\\', 'u', 'd', digits[(code>>8)&15], digits[(code>>4)&15], digits[code&15]}))
		s = s[3:]
	}
	w.put("\"")
}

func compareFrameFields(a, b frameField) int {
	return cmp.Compare(frameKeyIndex(a.key), frameKeyIndex(b.key))
}

func (w *frameWriter) object(obj frameObject, depth int) {
	if !slices.IsSortedFunc(obj, compareFrameFields) {
		obj = slices.Clone(obj)
		slices.SortStableFunc(obj, compareFrameFields)
	}
	w.put("{")
	for i, f := range obj {
		if w.err != nil {
			return
		}
		if i > 0 {
			w.put(",")
		}
		w.line(depth + 1)
		w.quoted(f.key)
		w.put(": ")
		w.value(f.value, depth+1)
	}
	if len(obj) > 0 {
		w.line(depth)
	}
	w.put("}")
}

func writeFrameList[T any](w *frameWriter, parts [][]T, depth int) {
	w.put("[")
	hasItems := false
	for _, items := range parts {
		for _, item := range items {
			if w.err != nil {
				return
			}
			if hasItems {
				w.put(",")
			}
			hasItems = true
			w.line(depth + 1)
			w.value(item, depth+1)
		}
	}
	if hasItems {
		w.line(depth)
	}
	w.put("]")
}

func (w *frameWriter) value(v any, depth int) {
	switch value := v.(type) {
	case frameObject:
		w.object(value, depth)
	case []any:
		writeFrameList(w, [][]any{value}, depth)
	case frameList:
		writeFrameList(w, value, depth)
	case []string:
		if value == nil {
			w.put("null")
		} else {
			writeFrameList(w, [][]string{value}, depth)
		}
	case string:
		w.quoted(value)
	case nil:
		w.put("null")
	case bool:
		w.put(strconv.FormatBool(value))
	case float64:
		switch {
		case math.IsInf(value, 0):
			w.put("null")
		case value == 0:
			w.put("0")
		default:
			raw, err := json.Marshal(value)
			if err != nil {
				w.err = err
				return
			}
			w.put(string(raw))
		}
	default:
		// Outbounds and generated routing rules use the same typed Go structs
		// and JSON field order as the built-in Default.
		raw, err := httpjson.Marshal(value)
		if err != nil {
			w.err = err
			return
		}
		var indented bytes.Buffer
		if err := json.Indent(&indented, raw, strings.Repeat("  ", depth), "  "); err != nil {
			w.err = err
			return
		}
		w.put(indented.String())
	}
}

func encodeFrameObject(doc frameObject) (string, error) {
	var w frameWriter
	w.object(doc, 0)
	return w.document()
}

func (w *frameWriter) document() (string, error) {
	w.put("\n")
	if w.err != nil {
		return "", w.err
	}
	return singboxJSONText(w.String()), nil
}
