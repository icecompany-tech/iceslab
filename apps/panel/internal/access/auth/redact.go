package auth

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

// RedactReply removes the server-only fields listed in token-secrets.ts at every
// depth. Work on the encoded reply so typed structs and embedded RawMessages
// have the same rules and the stored configuration is never modified.
func RedactReply(body any) (json.RawMessage, error) {
	raw, err := httpjson.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode restricted reply: %w", err)
	}
	filter := fieldFilter{raw: raw, decoder: json.NewDecoder(bytes.NewReader(raw))}
	filter.decoder.UseNumber()
	if err := filter.visit(); err != nil {
		return nil, fmt.Errorf("filter restricted reply: %w", err)
	}
	if filter.copied == 0 {
		return raw, nil
	}
	return append(filter.out, raw[filter.copied:]...), nil
}

func isServerSecret(key json.Token) bool {
	switch key {
	case "obfsPassword", "tlsKey", "realityPrivateKey", "serverPrivateKey", "serverPsk", "ssPassword":
		return true
	}
	return false
}

// The decoder locates object members; unchanged spans retain their original
// order, string escapes and numeric precision. httpjson.Marshal emits compact JSON.
type fieldFilter struct {
	raw     []byte
	decoder *json.Decoder
	out     []byte
	copied  int64
}

func (f *fieldFilter) visit() error {
	opening, err := f.decoder.Token()
	if err != nil {
		return fmt.Errorf("read JSON value: %w", err)
	}
	if opening != json.Delim('{') && opening != json.Delim('[') {
		return nil
	}
	kept := false
	for f.decoder.More() {
		if opening == json.Delim('{') {
			start := f.decoder.InputOffset()
			key, err := f.decoder.Token()
			if err != nil {
				return fmt.Errorf("read object key: %w", err)
			}
			// Fastify rebuilds ordinary objects; assigning __proto__ does not create a JSON member.
			if isServerSecret(key) || key == "__proto__" {
				var discard json.RawMessage
				if err := f.decoder.Decode(&discard); err != nil {
					return fmt.Errorf("skip private field: %w", err)
				}
				end := f.decoder.InputOffset()
				// For leading members drop the following comma. For later
				// members start already points to their preceding comma.
				if !kept && end < int64(len(f.raw)) && f.raw[end] == ',' {
					end++
				}
				if f.copied < start {
					f.out = append(f.out, f.raw[f.copied:start]...)
				}
				f.copied = end
				continue
			}
		}
		if err := f.visit(); err != nil {
			return err
		}
		kept = true
	}
	if _, err := f.decoder.Token(); err != nil {
		return fmt.Errorf("read closing delimiter: %w", err)
	}
	return nil
}
