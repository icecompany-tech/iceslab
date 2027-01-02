package linkmaterial

import (
	"bytes"
	"encoding/base64"
	"testing"
)

func TestGRESS2022IdentitiesAreDistinctCanonical32ByteKeys(t *testing.T) {
	cred, err := NewGRESS2022LinkCred(27003)
	if err != nil {
		t.Fatal(err)
	}
	server, user, ok := GRESS2022Identities(cred)
	if !ok || server == user {
		t.Fatalf("minted identities invalid: server=%q user=%q", server, user)
	}
	for _, encoded := range []string{server, user} {
		raw, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil || len(raw) != 32 {
			t.Fatalf("identity is not canonical 32-byte base64: %q", encoded)
		}
	}
	if bytes.Equal(mustDecode(server), mustDecode(user)) {
		t.Fatal("server and user identities are equal")
	}
}

func TestGRESS2022IdentitiesRejectMalformedOrEqualParts(t *testing.T) {
	validServer := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x11}, 32))
	validUser := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x22}, 32))
	for name, psk := range map[string]string{
		"missing user": validServer,
		"short server": base64.StdEncoding.EncodeToString([]byte("short")) + ":" + validUser,
		"same key":     validServer + ":" + validServer,
		"extra part":   validServer + ":" + validUser + ":extra",
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, ok := GRESS2022Identities(LinkCred{Protocol: "shadowsocks", Method: GRESS2022Method, Psk: psk}); ok {
				t.Fatal("malformed GRE SS2022 identities were accepted")
			}
		})
	}
}

func mustDecode(value string) []byte {
	raw, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		panic(err)
	}
	return raw
}
