// Package migrationpreview compares two complete synthetic snapshots without
// writing accounts, modifying access, or contacting external systems.
package migrationpreview

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"unicode/utf8"
)

type batch struct {
	Schema  int       `json:"schema"`
	Current []account `json:"current"`
	Desired []account `json:"desired"`
}

type account struct {
	ExternalID     string   `json:"externalId"`
	Plan           string   `json:"plan"`
	Status         string   `json:"status"`
	PaidUntil      string   `json:"paidUntil"`
	RemainingBytes int64    `json:"remainingBytes"`
	ResetAt        string   `json:"resetAt"`
	DeviceLimit    int      `json:"deviceLimit"`
	Rights         []string `json:"rights"`
	Denied         []string `json:"denied"`
	Leases         []lease  `json:"leases"`
}

type lease struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	NodeID    string    `json:"nodeId"`
	Until     string    `json:"until"`
	Status    string    `json:"status"`
	Addresses []address `json:"addresses"`
}

type address struct {
	Source   string `json:"sourceIp"`
	Target   string `json:"publicIp"`
	Keep     bool   `json:"keepIp"`
	Approved bool   `json:"replacementApproved"`
}

// V1 requires every field. A missing limit, null consent or duplicate owner
// must not be interpreted as a valid zero value or a last-writer-wins update.
// Derive the exact shape from the tags to keep the decoder and model in sync.
func shape(d *json.Decoder, t reflect.Type) bool {
	token, err := d.Token()
	if err != nil || token == nil {
		return false
	}
	if t.Kind() == reflect.Struct {
		if token != json.Delim('{') {
			return false
		}
		fields := make(map[string]reflect.Type, t.NumField())
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			fields[f.Tag.Get("json")] = f.Type
		}
		for d.More() {
			k, e := d.Token()
			key, ok := k.(string)
			if e != nil || !ok || fields[key] == nil || !shape(d, fields[key]) {
				return false
			}
			delete(fields, key)
		}
		end, e := d.Token()
		return e == nil && end == json.Delim('}') && len(fields) == 0
	}
	if t.Kind() == reflect.Slice {
		if token != json.Delim('[') {
			return false
		}
		for d.More() {
			if !shape(d, t.Elem()) {
				return false
			}
		}
		end, e := d.Token()
		return e == nil && end == json.Delim(']')
	}
	// json.Unmarshal below enforces the precise scalar type and range.
	_, compound := token.(json.Delim)
	return !compound
}

// Preview reads exactly one bounded JSON document. Errors never echo input.
func Preview(r io.Reader) (Report, error) {
	const maxBytes = 32 << 20
	raw, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil || len(raw) > maxBytes {
		return Report{}, errors.New("migration preview: unreadable input or limit exceeded")
	}
	var b batch
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if !utf8.Valid(raw) || !shape(d, reflect.TypeOf(b)) || json.Unmarshal(raw, &b) != nil || b.Schema != 1 {
		return Report{}, errors.New("migration preview: invalid schema 1 document")
	}
	return compare(b)
}
