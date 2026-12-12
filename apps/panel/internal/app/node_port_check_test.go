package app

import (
	"encoding/json"
	"testing"
)

func TestOtherTransportValue(t *testing.T) {
	holder := map[string]any{"kind": "profile", "name": "main", "port": 443, "transport": "tcp"}
	for _, tc := range []struct {
		name string
		in   map[string]any
		want string
	}{
		{name: "tcp holder for udp", in: holder, want: `{"holder":{"kind":"profile","name":"main","port":443,"transport":"tcp"}}`},
		{name: "udp holder for tcp", in: map[string]any{"kind": "core-service", "ownerKey": "api", "port": 443, "transport": "udp"}, want: `{"holder":{"kind":"core-service","ownerKey":"api","port":443,"transport":"udp"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := json.Marshal(otherTransportValue(tc.in))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
	got, err := json.Marshal(otherTransportValue(nil))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "null" {
		t.Fatalf("nil holder encoded as %s", got)
	}
}

func TestReservedPortsComplete(t *testing.T) {
	for _, raw := range []string{`null`, `{}`, `{"cores":[]}`, `{"cores":[{"name":"xray"}]}`, `{"cores":[{"name":"xray","reservedPorts":null}]}`, `{"cores":[{"name":"xray","reservedPorts":{}}]}`} {
		if reservedPortsComplete([]byte(raw)) {
			t.Fatalf("accepted partial inventory %s", raw)
		}
	}
	for _, raw := range []string{`{"cores":[{"name":"xray","reservedPorts":[]}]}`, `{"cores":[{"name":"xray","reservedPorts":[]},{"name":"singbox","reservedPorts":[]}]}`} {
		if !reservedPortsComplete([]byte(raw)) {
			t.Fatalf("rejected complete inventory %s", raw)
		}
	}
}
