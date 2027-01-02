package bindings

import "testing"

func TestBindingTransportUsesMergedOverrides(t *testing.T) {
	for _, tc := range []struct {
		protocol string
		config   string
		override map[string]any
		want     string
	}{
		{protocol: "xray", config: `{"network":"raw"}`, want: "tcp"},
		{protocol: "xray", config: `{"network":"raw"}`, override: map[string]any{"network": "kcp"}, want: "udp"},
		{protocol: "hysteria", config: `{}`, want: "udp"},
		{protocol: "amneziawg", config: `{}`, want: "udp"},
		{protocol: "tuic", config: `{}`, want: "udp"},
	} {
		if got := bindingTransport(tc.protocol, []byte(tc.config), tc.override); got != tc.want {
			t.Errorf("%s/%s: got %s want %s", tc.protocol, tc.config, got, tc.want)
		}
	}
}
