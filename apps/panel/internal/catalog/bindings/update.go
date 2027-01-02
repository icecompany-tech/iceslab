package bindings

import (
	"bytes"
	"encoding/json"
	"errors"
)

func existingOverrides(raw []byte) (map[string]any, error) {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return nil, errors.New("invalid stored binding overrides")
	}
	return out, nil
}

func sameStringPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func sameIntPtr(a, b *int32) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func sameJSON(a, b []byte) bool {
	aa, bb := bytes.TrimSpace(a), bytes.TrimSpace(b)
	if len(aa) == 0 || bytes.Equal(aa, []byte("null")) {
		return len(bb) == 0 || bytes.Equal(bb, []byte("null"))
	}
	if len(bb) == 0 || bytes.Equal(bb, []byte("null")) {
		return false
	}
	return bytes.Equal(aa, bb)
}
