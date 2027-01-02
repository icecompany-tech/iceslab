package httpjson

import (
	stdbytes "bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/andybalholm/brotli"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/klauspost/compress/zstd"
)

type parsedBodyKey struct{}
type parsedBody struct {
	value  any
	object []byte
}
type AbsentBody struct{}

// ParsedBody returns the parser result and whether the middleware ran.
// AbsentBody distinguishes an unframed empty request from JSON null.
func ParsedBody(ctx context.Context) (any, bool) {
	p, ok := ctx.Value(parsedBodyKey{}).(parsedBody)
	return p.value, ok
}

const BodyLimit = 1 << 20

// ParseBody runs after authentication and before scope authorization, as the
// Fastify content-type parser does. Schema validation belongs to the route itself.
func ParseBody(ctx huma.Context, next func(huma.Context)) {
	req, _ := humago.Unwrap(ctx)
	v, refusal := parseRequestBody(req)
	if refusal != nil {
		ctx.SetHeader("Content-Type", "application/json; charset=utf-8")
		ctx.SetStatus(refusal.Status)
		_ = json.NewEncoder(ctx.BodyWriter()).Encode(refusal.Body)
		return
	}
	p, wrapped := v.(parsedBody)
	if !wrapped {
		p = parsedBody{value: v}
	}
	next(huma.WithContext(ctx, context.WithValue(ctx.Context(), parsedBodyKey{}, p)))
}

func rejectedBody(status int, message string) *Answer {
	return &Answer{Status: status, Body: map[string]any{"error": "REQUEST_REJECTED", "message": message}}
}

const updateDecompressError = "Could not decompress the request payload using the provided encoding"

func readUpdateBody(src io.Reader, encoding string) ([]byte, *Answer) {
	if src == nil {
		src = stdbytes.NewReader(nil)
	}
	encoded, err := io.ReadAll(io.LimitReader(src, BodyLimit+1))
	if len(encoded) > BodyLimit {
		return nil, rejectedBody(413, "Request body is too large")
	}
	if err != nil {
		return nil, rejectedBody(400, "Error reading request body")
	}
	if encoding == "" || encoding == "identity" {
		return encoded, nil
	}
	input := stdbytes.NewReader(encoded)
	var data []byte
	if encoding == "zstd" {
		data, err = decodeUpdateZstd(encoded)
	} else {
		var r io.ReadCloser
		switch encoding {
		case "gzip":
			r, err = gzip.NewReader(input)
		case "deflate":
			r, err = zlib.NewReader(input)
		case "br":
			// Standard Brotli permits a window of at most 16 MiB.
			// LargeWindow is opt-in and is deliberately left off.
			r = io.NopCloser(brotli.NewReader(input))
		}
		if err == nil {
			defer func() { _ = r.Close() }()
			data, err = io.ReadAll(io.LimitReader(r, BodyLimit+1))
		}
	}
	if len(data) > BodyLimit || errors.Is(err, zstd.ErrDecoderSizeExceeded) {
		return nil, rejectedBody(413, "Request body is too large")
	}
	if err != nil {
		return nil, rejectedBody(400, updateDecompressError)
	}
	return data, nil
}

// A body must contain exactly one complete frame. Node's response to trailing
// data can depend on where socket reads split, which cannot define a stable edit.
func singleUpdateFrame(encoded []byte) bool {
	var h zstd.Header
	if h.Decode(encoded) != nil {
		return false
	}
	if h.Skippable {
		return uint64(len(encoded)-h.HeaderSize) == uint64(h.SkippableSize)
	}
	off := h.HeaderSize
	for len(encoded)-off >= 3 {
		b := encoded[off:]
		block := uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16
		off += 3
		size := int(block >> 3)
		switch (block >> 1) & 3 {
		case 1:
			size = 1 // run-length encoded block has one physical byte
		case 3:
			return false
		}
		if size > len(encoded)-off {
			return false
		}
		off += size
		if block&1 != 0 {
			if h.HasCheckSum {
				off += 4
			}
			return off == len(encoded)
		}
	}
	return false
}

func decodeUpdateZstd(encoded []byte) ([]byte, error) {
	if !singleUpdateFrame(encoded) {
		return nil, io.ErrUnexpectedEOF
	}
	// In single-threaded DecodeAll the caller's bounded destination doubles as
	// the frame history. A declared window does not allocate another history.
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true),
		zstd.WithDecoderMaxWindow(128<<20), zstd.WithDecoderMaxMemory(128<<20), zstd.WithDecodeAllCapLimit(true))
	if err != nil {
		return nil, fmt.Errorf("open Zstandard decoder: %w", err)
	}
	defer dec.Close()
	out, err := dec.DecodeAll(encoded, make([]byte, 0, BodyLimit))
	if err != nil {
		return nil, fmt.Errorf("decode Zstandard request: %w", err)
	}
	return out, nil
}

// JSONParseMessage keeps common JSON.parse diagnostics, including UTF-16 offsets.
// V8 quotes a bounded excerpt for unexpected tokens. This is a response to its author.
func JSONParseMessage(raw []byte) string {
	var value json.RawMessage
	err := json.Unmarshal(raw, &value)
	var syntaxErr *json.SyntaxError
	if !errors.As(err, &syntaxErr) {
		return "Invalid JSON"
	}
	pos := int(syntaxErr.Offset) - 1
	if strings.Contains(err.Error(), "unexpected end") {
		pos = len(raw)
		var probe json.RawMessage
		err = json.Unmarshal(append(stdbytes.Clone(raw), byte(0)), &probe)
	}
	if pos < 0 || pos > len(raw) {
		return "Invalid JSON"
	}
	reason := err.Error()
	var message string
	switch {
	case strings.Contains(reason, "invalid escape sequence") && strings.Contains(reason, `\u`):
		// Go 1.27 reports the end of the four-digit escape; V8 names its first invalid digit.
		start := stdbytes.LastIndex(raw[max(0, pos-6):min(len(raw), pos+1)], []byte(`\u`))
		if start >= 0 {
			first := max(0, pos-6) + start + 2
			for pos = first; pos < len(raw) && pos < first+4; pos++ {
				if strings.IndexByte("0123456789abcdefABCDEF", raw[pos]) < 0 {
					break
				}
			}
		}
		message = "Bad Unicode escape in JSON"
	case strings.Contains(reason, "invalid escape sequence") && pos < len(raw):
		message = "Bad escaped character in JSON"
	case strings.Contains(reason, "in string literal") || strings.HasSuffix(reason, " in string") && !strings.Contains(reason, "escape sequence"):
		if pos == len(raw) {
			message = "Unterminated string in JSON"
		} else {
			message = "Bad control character in string literal in JSON"
		}
	case strings.Contains(reason, "in string escape code") && pos < len(raw):
		message = "Bad escaped character in JSON"
	case strings.Contains(reason, "hexadecimal character escape"):
		message = "Bad Unicode escape in JSON"
	case strings.Contains(reason, "in exponent of numeric literal"):
		message = "Exponent part is missing a number in JSON"
	case strings.Contains(reason, "after decimal point in numeric literal"):
		message = "Unterminated fractional number in JSON"
	case strings.Contains(reason, "in numeric literal"):
		switch {
		case pos > 0 && raw[pos-1] == '.':
			message = "Unterminated fractional number in JSON"
		case pos > 0 && (raw[pos-1] == 'e' || raw[pos-1] == 'E' || (pos > 1 && (raw[pos-2] == 'e' || raw[pos-2] == 'E') && (raw[pos-1] == '-' || raw[pos-1] == '+'))):
			message = "Exponent part is missing a number in JSON"
		default:
			message = "No number after minus sign in JSON"
		}
	case pos > 0 && pos < len(raw) && raw[pos-1] == '0' && raw[pos] >= '0' && raw[pos] <= '9':
		message = "Unexpected number in JSON"
	case strings.Contains(reason, "beginning of object key string"):
		if stdbytes.HasSuffix(stdbytes.TrimSpace(raw[:pos]), []byte(",")) {
			message = "Expected double-quoted property name in JSON"
		} else {
			message = "Expected property name or '}' in JSON"
		}
	case strings.Contains(reason, "after object key:value pair"):
		message = "Expected ',' or '}' after property value in JSON"
	case strings.Contains(reason, "after object key"):
		message = "Expected ':' after property name in JSON"
	case strings.Contains(reason, "after array element"):
		message = "Expected ',' or ']' after array element in JSON"
	case strings.Contains(reason, "after top-level value"):
		message = "Unexpected non-whitespace character after JSON"
	default:
		if pos == len(raw) {
			return "Unexpected end of JSON input"
		}
		s := string(raw)
		switch s {
		case "undefined", "Infinity", "NaN", "[object Object]":
			return fmt.Sprintf("\"%s\" is not valid JSON", s)
		}
		units := utf16.Encode([]rune(s))
		at := UTF16Length(string(raw[:pos]))
		left, right, begin, end := "", "", 0, len(units)
		if end > 20 {
			if at >= 10 {
				left, begin = "...", at-10
			}
			if end-at > 10 {
				right, end = "...", at+10
			}
		}
		token, _ := utf8.DecodeRune(raw[pos:])
		return fmt.Sprintf("Unexpected token '%c', %s\"%s\"%s is not valid JSON", token, left, string(utf16.Decode(units[begin:end])), right)
	}
	prefix := string(raw[:pos])
	normalized := strings.ReplaceAll(strings.ReplaceAll(prefix, "\r\n", "\n"), "\r", "\n")
	line := strings.Count(normalized, "\n") + 1
	column := UTF16Length(normalized[strings.LastIndexByte(normalized, '\n')+1:]) + 1
	return fmt.Sprintf("%s at position %d (line %d column %d)", message, UTF16Length(prefix), line, column)
}
