// Package httpjson writes JSON the way the old backend's JSON.stringify does: no
// newline after it and no escaping of < > &. A client comparing bytes, or a body
// length in a test, must not be able to tell which process answered.
package httpjson

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
)

// Marshal encodes v.
func Marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("encode: %w", err)
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// Write answers with v.
func Write(w http.ResponseWriter, status int, v any) {
	blob, err := Marshal(v)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(blob)
}
