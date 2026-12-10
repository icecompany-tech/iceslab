package render

import (
	"strings"
	"testing"
)

func TestOutlineObjectAndSelection(t *testing.T) {
	first := ConfigEndpoint{Protocol: "shadowsocks", Key: "first", Method: "chacha20-ietf-poly1305", Password: "pw-de-1",
		Link: RealityLink{Name: "2cf24dba", Host: "de.example.com", Port: 8388}}
	byID := first
	byID.Key, byID.Link.Host, byID.Link.Name, byID.Password = "hello", "other.example", "other", "pw-2"
	unsupported := first
	unsupported.Key, unsupported.Method, unsupported.Link.Name = "unavailable", "2022-blake3-aes-128-gcm", "unavailable"
	rows := []ConfigEndpoint{{Protocol: "hysteria"}, unsupported, first, byID}

	// Same complete legacy object as Fastify's outline-object.json fixture.
	want := "{\n  \"server\": \"de.example.com\",\n  \"server_port\": 8388,\n  \"method\": \"chacha20-ietf-poly1305\",\n  \"password\": \"pw-de-1\"\n}\n"
	if got, err := BuildOutline(rows, ""); got != want || err != nil {
		t.Fatalf("first available server: %q, %v", got, err)
	}
	for _, selector := range []string{"other", "2cf24dba"} {
		got, err := BuildOutline(rows, selector)
		if err != nil || !strings.Contains(got, "\"server\": \"other.example\"") {
			t.Fatalf("select %q: %q, %v", selector, got, err)
		}
	}
	rows[3].Link.Name = "renamed"
	if got, err := BuildOutline(rows, "2cf24dba"); err != nil || !strings.Contains(got, "other.example") {
		t.Fatalf("stable ID after rename: %q, %v", got, err)
	}
	for _, selector := range []string{"other", "RENAMED", "unavailable"} {
		if got, err := BuildOutline(rows, selector); got != "" || err != nil {
			t.Fatalf("unsupported or missing %q: %q, %v", selector, got, err)
		}
	}
	if got, err := BuildOutline(rows[:2], ""); got != "" || err != nil {
		t.Fatalf("no eligible server: %q, %v", got, err)
	}
}

func TestOutlineJSONStringifyEscapes(t *testing.T) {
	e := ConfigEndpoint{Protocol: "shadowsocks", Password: "a&<>\u2028\\u2028\"\n"}
	got, err := BuildOutline([]ConfigEndpoint{e}, "")
	if err != nil || !strings.Contains(got, "\"password\": \"a&<>\u2028\\\\u2028\\\"\\n\"") {
		t.Fatalf("JSON.stringify quoting: %q, %v", got, err)
	}
}
