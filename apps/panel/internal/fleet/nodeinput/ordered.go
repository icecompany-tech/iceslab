package nodeinput

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
)

type ordered struct {
	keys   []string
	values map[string]any
}

// Zod enumerates unknown keys and partial records in ECMAScript property order.
func jsIndex(k string) uint64 {
	n, e := strconv.ParseUint(k, 10, 32)
	if e == nil && strconv.FormatUint(n, 10) == k {
		return n
	}
	return 4294967295
}
func readBody(b []byte) (any, error) {
	if !json.Valid(b) {
		return nil, fmt.Errorf("invalid JSON")
	}
	return readValue(json.NewDecoder(bytes.NewReader(b)))
}
func readValue(d *json.Decoder) (any, error) {
	v, e := d.Token()
	if e != nil {
		return nil, fmt.Errorf("read JSON token: %w", e)
	}
	switch v {
	case json.Delim('{'):
		m := &ordered{values: map[string]any{}}
		for d.More() {
			t, e := d.Token()
			if e != nil {
				return nil, fmt.Errorf("read JSON token: %w", e)
			}
			k := t.(string)
			x, e := readValue(d)
			if e != nil {
				return nil, fmt.Errorf("read JSON token: %w", e)
			}
			if _, found := m.values[k]; !found {
				m.keys = append(m.keys, k)
			}
			m.values[k] = x
		}
		sort.SliceStable(m.keys, func(i, j int) bool { return jsIndex(m.keys[i]) < jsIndex(m.keys[j]) })
		_, e = d.Token()
		if e != nil {
			return nil, fmt.Errorf("end object: %w", e)
		}
		return m, nil
	case json.Delim('['):
		a := []any{}
		for d.More() {
			x, e := readValue(d)
			if e != nil {
				return nil, fmt.Errorf("read JSON token: %w", e)
			}
			a = append(a, x)
		}
		_, e = d.Token()
		if e != nil {
			return nil, fmt.Errorf("end array: %w", e)
		}
		return a, nil
	}
	return v, nil
}
