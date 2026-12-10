package auth_test

import (
	"encoding/json"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
)

func TestRedactReply(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"ordinary object rebuild", `{"nested":{"__proto__":{"x":1},"ok":true}}`, `{"nested":{"ok":true}}`},
		{"all fields", `{"tlsKey":1,"serverPsk":null,"ssPassword":[1]}`, `{}`},
		{"mixed object and array", `{"config":[{"obfsPassword":1,"z":9007199254740993,"serverPrivateKey":"example","a":{"realityPrivateKey":true,"publicKey":"<public>"},"tlsKey":null},["ssPassword"]],"n":1.20}`, `{"config":[{"z":9007199254740993,"a":{"publicKey":"<public>"}},["ssPassword"]],"n":1.20}`},
		{"escaped field", `{"keep":{},"tls\u004bey":{"private":"example"},"last":[]}`, `{"keep":{},"last":[]}`},
		{"escaped string value", `[{"message":"\"tlsKey\":\"value\""}]`, `[{"message":"\"tlsKey\":\"value\""}]`},
		{"adjacent trailing fields", `{"public":false,"serverPsk":{},"ssPassword":[]}`, `{"public":false}`},
		{"nested before a removed sibling", `{"a":{"tlsKey":1,"keep":2},"ssPassword":false,"b":{"tlsKey":1}}`, `{"a":{"keep":2},"b":{}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := json.RawMessage(tc.input)
			got, err := auth.RedactReply(src)
			if err != nil || string(got) != tc.want || string(src) != tc.input {
				t.Fatalf("redacted reply %s, error %v", got, err)
			}
		})
	}
	if got, err := auth.RedactReply(json.RawMessage(`{"tlsKey":`)); err == nil || got != nil {
		t.Fatal("invalid JSON must never be published")
	}
}
