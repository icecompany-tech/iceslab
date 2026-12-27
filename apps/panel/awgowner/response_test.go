package awgowner

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestPositiveFieldIsStrict(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want int64
	}{
		{name: "positive", raw: `{"revision":7}`, want: 7},
		{name: "zero", raw: `{"revision":0}`},
		{name: "missing", raw: `{}`},
		{name: "unknown", raw: `{"revision":7,"extra":1}`},
		{name: "duplicate", raw: `{"revision":7,"revision":8}`},
		{name: "null", raw: `{"revision":null}`},
		{name: "trailing", raw: `{"revision":7} 1`},
		{name: "string", raw: `{"revision":"7"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := positiveField([]byte(tc.raw), "revision")
			if tc.want == 0 {
				if err != ErrResponse || got != 0 {
					t.Fatalf("got %d, %v; want refusal", got, err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %d, %v; want %d", got, err, tc.want)
			}
		})
	}
}

func TestParseIssueGenerationAndPSK(t *testing.T) {
	op, binding, device := uuid.New(), uuid.New(), Device{ID: uuid.New(), PublicKey: awgKey(2), Revision: 4}
	cfg := Config{BindingID: binding}
	raw := issuePayload(t, cfg, op, device, false, "")
	if got, err := parseIssue(raw, cfg, op, device); err != nil || got != 9 {
		t.Fatalf("generation 1: got %d, %v", got, err)
	}

	psk := strings.Repeat("a", 64)
	device.PSKSHA256 = psk
	if _, err := parseIssue(issuePayload(t, cfg, op, device, false, psk), cfg, op, device); err != nil {
		t.Fatalf("PSK issue refused: %v", err)
	}
	if _, err := parseIssue(issuePayload(t, cfg, op, Device{ID: device.ID, PublicKey: device.PublicKey, Revision: device.Revision}, false, ""), cfg, op, device); err == nil {
		t.Fatal("missing requested PSK was accepted")
	}

	cfg.Generation3 = true
	raw = issuePayload(t, cfg, op, device, true, psk)
	if got, err := parseIssue(raw, cfg, op, device); err != nil || got != 9 {
		t.Fatalf("generation 3: got %d, %v", got, err)
	}
	if _, err := parseIssue(issuePayload(t, Config{BindingID: binding}, op, device, false, psk), cfg, op, device); err == nil {
		t.Fatal("missing geometry3 was accepted")
	}
	if _, err := parseIssue(issuePayload(t, Config{BindingID: binding}, op, device, true, psk), Config{BindingID: binding}, op, device); err == nil {
		t.Fatal("unexpected geometry3 was accepted for generation 1")
	}
	if _, err := parseIssue(replaceField(t, raw, "obfuscation", []byte(`{"jc":1}`)), cfg, op, device); err == nil {
		t.Fatal("generation 3 obfuscation was not required to be empty")
	}
	if _, err := parseIssue(replaceField(t, raw, "geometry3", []byte(`{"mtu":null}`)), cfg, op, device); err == nil {
		t.Fatal("null nested geometry field was accepted")
	}
}

func TestParseIssueRejectsMismatchesAndMalformedMaterial(t *testing.T) {
	op, binding, device := uuid.New(), uuid.New(), Device{ID: uuid.New(), PublicKey: awgKey(2), Revision: 4}
	cfg := Config{BindingID: binding}
	base := issuePayload(t, cfg, op, device, false, "")
	for _, tc := range []struct {
		name string
		edit func(map[string]any)
	}{
		{name: "operation", edit: func(v map[string]any) { v["operationId"] = uuid.NewString() }},
		{name: "binding", edit: func(v map[string]any) { v["bindingId"] = uuid.NewString() }},
		{name: "device", edit: func(v map[string]any) { v["deviceId"] = uuid.NewString() }},
		{name: "revision", edit: func(v map[string]any) { v["revision"] = 5 }},
		{name: "public key", edit: func(v map[string]any) { v["publicKey"] = awgKey(3) }},
		{name: "host", edit: func(v map[string]any) { v["host"] = "router.example.test" }},
		{name: "ip", edit: func(v map[string]any) { v["ip"] = "::ffff:10.66.66.2" }},
		{name: "port", edit: func(v map[string]any) { v["port"] = 65536 }},
		{name: "server key", edit: func(v map[string]any) { v["serverPublicKey"] = base64.StdEncoding.EncodeToString(make([]byte, 32)) }},
		{name: "server equals device", edit: func(v map[string]any) { v["serverPublicKey"] = device.PublicKey }},
		{name: "obfuscation", edit: func(v map[string]any) { v["obfuscation"] = map[string]any{"unexpected": 1} }},
		{name: "unknown", edit: func(v map[string]any) { v["unexpected"] = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var fields map[string]any
			if err := json.Unmarshal(base, &fields); err != nil {
				t.Fatal(err)
			}
			tc.edit(fields)
			changed, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := parseIssue(changed, cfg, op, device); got != 0 || err != ErrResponse {
				t.Fatalf("got %d, %v; want refusal", got, err)
			}
		})
	}
	if got, err := parseIssue(append(base, []byte(" ")...), cfg, op, device); err != nil || got != 9 {
		t.Fatalf("trailing whitespace was rejected: %d, %v", got, err)
	}
	if _, err := parseIssue(append(base, []byte(" 1")...), cfg, op, device); err != ErrResponse {
		t.Fatalf("trailing value returned %v", err)
	}
	if _, err := parseIssue(replaceField(t, base, "obfuscation", []byte(`{"jc":1,"jc":2}`)), cfg, op, device); err != ErrResponse {
		t.Fatalf("duplicate nested obfuscation returned %v", err)
	}
	if _, err := parseIssue(replaceField(t, base, "obfuscation", []byte(`{"jc":null}`)), cfg, op, device); err != ErrResponse {
		t.Fatalf("null nested obfuscation returned %v", err)
	}
	if _, err := parseIssue(append(base[:len(base)-1], 0xff, '}'), cfg, op, device); err != ErrResponse {
		t.Fatalf("invalid UTF-8 returned %v", err)
	}
}

func replaceField(t *testing.T, raw []byte, key string, value json.RawMessage) []byte {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	fields[key] = value
	changed, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return changed
}

func issuePayload(t *testing.T, cfg Config, operation uuid.UUID, device Device, geometry bool, psk string) []byte {
	t.Helper()
	fields := map[string]any{
		"operationId":      operation.String(),
		"host":             "127.0.0.1",
		"bindingId":        cfg.BindingID.String(),
		"deliveryRevision": 9,
		"revision":         device.Revision,
		"deviceId":         device.ID.String(),
		"publicKey":        device.PublicKey,
		"ip":               "10.66.66.2",
		"port":             51820,
		"serverPublicKey":  awgKey(3),
		"obfuscation":      map[string]any{},
	}
	if psk != "" {
		fields["pskSha256"] = psk
	}
	if geometry {
		fields["geometry3"] = validGeometry3(t)
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func validGeometry3(t *testing.T) map[string]any {
	t.Helper()
	return map[string]any{
		"mtu": 1280, "jc": 3, "jmin": 5, "jmax": 7, "s1": 20, "s2": 21, "s3": 22, "s4": 23,
		"h1": "16-20", "h2": "30-34", "h3": "40-44", "h4": "50-54", "i1": "<rc 12>",
		"headerProtectionKey": awgKey(4), "contentPaddingAddition": "1-3", "rekeyAfterTime": "60-90",
		"rekeyTimeout": "3-6", "rejectAfterTime": "210-250", "keepaliveTimeout": "20-30",
		"maxHandshakeAttempts": "8-10", "randomTrailers": true,
	}
}

func awgKey(fill byte) string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{fill}, 32))
}
