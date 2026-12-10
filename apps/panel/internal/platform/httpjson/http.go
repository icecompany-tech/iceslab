// Package httpjson writes JSON the way the old backend's JSON.stringify does: no
// newline after it and no escaping of < > &. A client comparing bytes, or a body
// length in a test, must not be able to tell which process answered.
package httpjson

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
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

// MissingID echoes the validated id exactly as requested, including UUID letter case.
func MissingID(resource, id string) *Answer {
	return &Answer{Status: http.StatusNotFound, Body: map[string]any{"error": "NOT_FOUND", "message": resource + " " + id + " not found"}}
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

// ReadRequestBody applies the same content negotiation, framing and size limits
// to a net/http route as ParseBody applies to Huma.
func ReadRequestBody(req *http.Request) (any, *Answer) {
	v, refused := parseRequestBody(req)
	if parsed, ok := v.(parsedBody); ok {
		return parsed.value, refused
	}
	return v, refused
}

func parseRequestBody(req *http.Request) (any, *Answer) {
	encoding := req.Header.Get("Content-Encoding")
	switch encoding {
	case "", "identity", "gzip", "deflate", "br", "zstd":
	default:
		return nil, rejectedBody(415, "Unsupported Content-Encoding: "+encoding)
	}
	if len(req.Header.Values("Content-Type")) == 0 {
		// Fastify decides whether to invoke a parser from the request framing.
		// An empty chunked stream still needs a supported media type.
		length := req.Header.Values("Content-Length")
		if len(req.TransferEncoding) == 0 && req.ContentLength == 0 && (len(length) == 0 || length[0] == "0") {
			return AbsentBody{}, nil
		}
		return nil, rejectedBody(415, "Unsupported Media Type")
	}
	mediaType, _, _ := strings.Cut(req.Header.Get("Content-Type"), ";")
	mediaType = strings.ToLower(strings.TrimSpace(mediaType))
	if mediaType != "application/json" && mediaType != "text/plain" {
		return nil, rejectedBody(415, "Unsupported Media Type")
	}
	raw, refused := readUpdateBody(req.Body, encoding)
	if refused != nil {
		return nil, refused
	}
	if mediaType == "text/plain" {
		return string(raw), nil
	}
	// app.ts accepts even a whitespace-only JSON body as an empty edit.
	const jsWhitespace = " \t\n\r\v\f\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff"
	if len(bytes.Trim(raw, jsWhitespace)) == 0 {
		return map[string]any{}, nil
	}
	if !json.Valid(raw) {
		return nil, rejectedBody(400, JSONParseMessage(raw))
	}
	var value any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber() // even 1e309 parses in JavaScript; Zod rejects it at the field.
	if err := d.Decode(&value); err != nil {
		return nil, rejectedBody(400, "Invalid JSON")
	}
	if _, object := value.(map[string]any); object {
		return parsedBody{value: value, object: raw}, nil
	}
	return value, nil
}
