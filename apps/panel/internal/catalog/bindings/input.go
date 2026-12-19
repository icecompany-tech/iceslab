package bindings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"unicode/utf8"

	"github.com/google/uuid"
)

type CreateInput struct {
	ProfileID  uuid.UUID
	NodeID     uuid.UUID
	Port       int32
	PublicHost *string
	PublicPort *int32
	Overrides  map[string]any
	Enabled    bool
}

// UpdateInput keeps presence separate from the value for nullable fields.
// An omitted field leaves the stored value untouched; a present null clears it.
type UpdateInput struct {
	Port          *int32
	PublicHost    *string
	PublicHostSet bool
	PublicPort    *int32
	PublicPortSet bool
	Overrides     map[string]any
	OverridesSet  bool
	Enabled       *bool
}

var publicHostRE = regexp.MustCompile(`^([a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?\.)*[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
var bindingUUIDRE = regexp.MustCompile(`^([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}|00000000-0000-0000-0000-000000000000|ffffffff-ffff-ffff-ffff-ffffffffffff)$`)

func ParseCreate(raw []byte) (CreateInput, error) {
	var fields map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&fields); err != nil || fields == nil {
		return CreateInput{}, errors.New("body must be an object")
	}
	var out CreateInput
	var err error
	if out.ProfileID, err = requiredUUID(fields, "profileId"); err != nil {
		return CreateInput{}, err
	}
	if out.NodeID, err = requiredUUID(fields, "nodeId"); err != nil {
		return CreateInput{}, err
	}
	port, err := requiredInt(fields, "port")
	if err != nil || port < 1 || port > 65535 {
		return CreateInput{}, errors.New("port must be an integer from 1 to 65535")
	}
	out.Port = int32(port)
	out.Enabled = true
	if value, ok := fields["enabled"]; ok {
		if string(value) == "null" {
			return CreateInput{}, errors.New("enabled must be a boolean")
		}
		if err := json.Unmarshal(value, &out.Enabled); err != nil {
			return CreateInput{}, errors.New("enabled must be a boolean")
		}
	}
	if value, ok := fields["publicHost"]; ok {
		var host string
		if string(value) == "null" || json.Unmarshal(value, &host) != nil {
			return CreateInput{}, errors.New("publicHost is invalid")
		}
		if host != "" && (utf8.RuneCountInString(host) > 253 || !publicHostRE.MatchString(host)) {
			return CreateInput{}, errors.New("publicHost is invalid")
		}
		if host != "" {
			out.PublicHost = &host
		}
	}
	if value, ok := fields["publicPort"]; ok {
		n, err := intValue(value)
		if err != nil || n < 1 || n > 65535 {
			return CreateInput{}, errors.New("publicPort must be an integer from 1 to 65535")
		}
		v := int32(n)
		out.PublicPort = &v
	}
	if value, ok := fields["overrides"]; ok {
		if string(value) == "null" || json.Unmarshal(value, &out.Overrides) != nil || out.Overrides == nil {
			return CreateInput{}, errors.New("overrides must be an object")
		}
	}
	return out, nil
}

// ParseUpdate mirrors UpdateBindingSchema. Unknown keys are ignored, as with
// the Zod object used by the existing Fastify route.
func ParseUpdate(raw []byte) (UpdateInput, error) {
	var fields map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&fields); err != nil || fields == nil {
		return UpdateInput{}, errors.New("body must be an object")
	}
	var out UpdateInput
	if value, ok := fields["port"]; ok {
		n, err := intValue(value)
		if err != nil || n < 1 || n > 65535 {
			return UpdateInput{}, errors.New("port must be an integer from 1 to 65535")
		}
		v := int32(n)
		out.Port = &v
	}
	if value, ok := fields["publicHost"]; ok {
		out.PublicHostSet = true
		if string(value) != "null" {
			var host string
			if json.Unmarshal(value, &host) != nil {
				return UpdateInput{}, errors.New("publicHost is invalid")
			}
			if host != "" {
				if utf8.RuneCountInString(host) > 253 || !publicHostRE.MatchString(host) {
					return UpdateInput{}, errors.New("publicHost is invalid")
				}
				out.PublicHost = &host
			}
		}
	}
	if value, ok := fields["publicPort"]; ok {
		out.PublicPortSet = true
		if string(value) != "null" {
			n, err := intValue(value)
			if err != nil || n < 1 || n > 65535 {
				return UpdateInput{}, errors.New("publicPort must be an integer from 1 to 65535")
			}
			v := int32(n)
			out.PublicPort = &v
		}
	}
	if value, ok := fields["overrides"]; ok {
		out.OverridesSet = true
		if string(value) != "null" {
			if json.Unmarshal(value, &out.Overrides) != nil || out.Overrides == nil {
				return UpdateInput{}, errors.New("overrides must be an object")
			}
		}
	}
	if value, ok := fields["enabled"]; ok {
		if string(value) == "null" {
			return UpdateInput{}, errors.New("enabled must be a boolean")
		}
		var enabled bool
		if json.Unmarshal(value, &enabled) != nil {
			return UpdateInput{}, errors.New("enabled must be a boolean")
		}
		out.Enabled = &enabled
	}
	return out, nil
}

func requiredUUID(fields map[string]json.RawMessage, key string) (uuid.UUID, error) {
	value, ok := fields[key]
	if !ok {
		return uuid.Nil, errors.New(key + " is required")
	}
	var text string
	if json.Unmarshal(value, &text) != nil {
		return uuid.Nil, errors.New(key + " must be a UUID")
	}
	id, err := uuid.Parse(text)
	if err != nil || !bindingUUIDRE.MatchString(text) {
		return uuid.Nil, errors.New(key + " must be a UUID")
	}
	return id, nil
}

func requiredInt(fields map[string]json.RawMessage, key string) (int, error) {
	value, ok := fields[key]
	if !ok {
		return 0, errors.New(key + " is required")
	}
	n, err := intValue(value)
	if err != nil {
		return 0, errors.New(key + " must be an integer")
	}
	return n, nil
}

func intValue(raw []byte) (int, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || (trimmed[0] != '-' && (trimmed[0] < '0' || trimmed[0] > '9')) {
		return 0, errors.New("not an integer")
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err != nil {
		return 0, fmt.Errorf("decode integer: %w", err)
	}
	text := n.String()
	if text == "" {
		return 0, errors.New("empty number")
	}
	value, err := strconv.ParseInt(text, 10, 32)
	if err != nil || strconv.Itoa(int(value)) != text {
		return 0, errors.New("not an integer")
	}
	return int(value), nil
}
