//go:build linux

package server

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

const e4AWG3ExtendedSettings = "HeaderProtectionKey ContentPaddingAddition RekeyAfterTime RekeyTimeout RejectAfterTime KeepaliveTimeout MaxHandshakeAttempts"

// Translate the panel fixture independently of the adapter's config renderer.
func e4AWG3GeometrySettings(t *testing.T, raw []byte) map[string]string {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		t.Fatal("invalid AWG 3.1 geometry fixture")
	}
	var mtu int
	var trailers bool
	if json.Unmarshal(fields["mtu"], &mtu) != nil || mtu != 1376 ||
		json.Unmarshal(fields["randomTrailers"], &trailers) != nil || !trailers {
		t.Fatal("expected AWG 3.1 geometry with MTU 1376 and random trailers")
	}
	want := map[string]string{"MTU": "1376", "RandomTrailers": "on"}
	for name := range strings.FieldsSeq("Jc Jmin Jmax S1 S2 S3 S4") {
		field := strings.ToLower(name[:1]) + name[1:]
		var value *int
		if json.Unmarshal(fields[field], &value) != nil || value == nil {
			t.Fatalf("invalid AWG 3.1 geometry field %s", name)
		}
		want[name] = strconv.Itoa(*value)
	}
	for name := range strings.FieldsSeq("H1 H2 H3 H4 I1 I2 I3 I4 I5 " + e4AWG3ExtendedSettings) {
		field := strings.ToLower(name[:1]) + name[1:]
		var value *string
		if json.Unmarshal(fields[field], &value) != nil || value == nil || (*value == "" && name[0] != 'I') {
			t.Fatalf("invalid AWG 3.1 geometry field %s", name)
		}
		want[name] = *value
	}
	return want
}

func checkE4AWGInterface(t *testing.T, conf, key string, geometry map[string]string, step string, peers int) {
	t.Helper()
	iface, _, _ := strings.Cut(conf, "\n[Peer]")
	iface += "\n"
	if !strings.HasPrefix(iface, "[Interface]\n") || strings.Count(conf, "[Peer]") != peers {
		t.Fatalf("incorrect AWG section or peer count at %s", step)
	}
	check := func(name, want string) {
		t.Helper()
		prefix := "\n" + name + " = "
		if want == "" {
			if strings.Contains(iface, prefix) {
				t.Fatalf("unexpected AWG setting %s at %s", name, step)
			}
			return
		}
		if strings.Count(iface, prefix) != 1 || !strings.Contains(iface, prefix+want+"\n") {
			t.Fatalf("incorrect AWG setting %s at %s", name, step)
		}
	}
	check("PrivateKey", key)
	check("ListenPort", "51820")
	check("Address", "10.66.66.1/24")
	if geometry == nil {
		for name := range strings.FieldsSeq("MTU RandomTrailers " + e4AWG3ExtendedSettings) {
			check(name, "")
		}
		return
	}
	for name, value := range geometry {
		check(name, value)
	}
}
