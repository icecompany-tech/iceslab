package awgprofile

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

var ErrInvalid = errors.New("invalid AWG 3.1 client geometry")

func validMaterialKey(raw string) bool {
	key, err := base64.StdEncoding.Strict().DecodeString(raw)
	return err == nil && len(key) == 32 && !bytes.Equal(key, make([]byte, 32)) && base64.StdEncoding.EncodeToString(key) == raw
}

// Geometry3 is the allowlisted client projection of nodes.awg3_geometry and
// the corresponding ordered values in the existing agent receipt contract.
// It contains shared client material. Never log or publish a raw node row.
type Geometry3 struct {
	Client json.RawMessage
	Shape  []any
}

// Parse the same unsigned decimal singletons and closed intervals the client
// consumes. Reject ambiguous text even if a server parser would trim it.
func geometrySpan(v string, minValue, maxValue int64) ([2]int64, bool) {
	var pair [2]int64
	low, high, rangeSet := strings.Cut(v, "-")
	if !rangeSet {
		high = low
	}
	for i, s := range []string{low, high} {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < minValue || n > maxValue || strconv.FormatInt(n, 10) != s {
			return pair, false
		}
		pair[i] = n
	}
	return pair, pair[0] <= pair[1]
}

// The node also validates effective interface settings before it can ACK.
// Do not substitute profile 1.x defaults for missing 3.1 settings.
func ParseGeometry3(raw []byte) (*Geometry3, error) {
	var fields map[string]json.RawMessage
	if len(raw) > 32<<10 || json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, ErrInvalid
	}
	var shape []any
	client := make(map[string]any, len(fields))
	take := func(name string, value any) bool {
		data, ok := fields[name]
		if !ok || string(data) == "null" || json.Unmarshal(data, value) != nil {
			return false
		}
		delete(fields, name)
		return true
	}
	var scalars [8]uint16
	for i, name := range []string{"mtu", "jc", "jmin", "jmax", "s1", "s2", "s3", "s4"} {
		if !take(name, &scalars[i]) {
			return nil, ErrInvalid
		}
		client[name] = scalars[i]
		shape = append(shape, scalars[i])
	}
	if scalars[0] < 1280 || scalars[0] > 1420 || int(scalars[0])+int(scalars[7])+60 > 1500 || scalars[2] >= scalars[3] || scalars[3] > 1000 {
		return nil, ErrInvalid
	}
	sizes := map[int]bool{}
	for i, base := range []int{148, 92, 64, 32} {
		n := int(scalars[i+4])
		if n < 12 || sizes[base+n] {
			return nil, ErrInvalid
		}
		sizes[base+n] = true
	}
	span := func(name string, minValue, maxValue int64) ([2]int64, bool) {
		var text string
		if !take(name, &text) {
			return [2]int64{}, false
		}
		v, ok := geometrySpan(text, minValue, maxValue)
		shape = append(shape, v)
		client[name] = text
		return v, ok
	}
	var headers [][2]int64
	for _, name := range []string{"h1", "h2", "h3", "h4"} {
		h, ok := span(name, 16, 1<<31-1)
		if !ok {
			return nil, ErrInvalid
		}
		for _, other := range headers {
			if h[0] <= other[1] && other[0] <= h[1] {
				return nil, ErrInvalid
			}
		}
		headers = append(headers, h)
	}
	// Leave room in the client QR for fixed fields, timing ranges and keys.
	remaining := 768
	for _, name := range []string{"i1", "i2", "i3", "i4", "i5"} {
		var text string
		if _, ok := fields[name]; ok && !take(name, &text) {
			return nil, ErrInvalid
		}
		// Keep the literal INI character set aligned with the adapter.
		if name == "i1" && strings.TrimSpace(text) == "" {
			return nil, ErrInvalid
		}
		if len(text) > 512 || len(text) > remaining || strings.Trim(text, "0123456789abcdefABCDEFxX<> rt") != "" {
			return nil, ErrInvalid
		}
		remaining -= len(text)
		shape = append(shape, text)
		client[name] = text
	}
	var key string
	if !take("headerProtectionKey", &key) || !validMaterialKey(key) {
		return nil, ErrInvalid
	}
	shape = append(shape, key)
	client["headerProtectionKey"] = key
	var ranges [6][2]int64
	for i, name := range []string{"contentPaddingAddition", "rekeyAfterTime", "rekeyTimeout", "rejectAfterTime", "keepaliveTimeout", "maxHandshakeAttempts"} {
		v, ok := span(name, 1, 65535)
		if !ok {
			return nil, ErrInvalid
		}
		ranges[i] = v
	}
	reject := ranges[3][0]
	if reject < 180 || reject <= ranges[1][1] || reject <= ranges[2][1]+ranges[4][1] {
		return nil, ErrInvalid
	}
	var random bool
	if !take("randomTrailers", &random) || !random || len(fields) != 0 {
		return nil, ErrInvalid
	}
	client["randomTrailers"] = random
	data, err := json.Marshal(client)
	if err != nil {
		return nil, ErrInvalid
	}
	return &Geometry3{Client: data, Shape: append(shape, random)}, nil
}
