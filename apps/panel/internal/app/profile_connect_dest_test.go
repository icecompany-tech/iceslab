package app

import "testing"

func TestProjectProfileConnectDest(t *testing.T) {
	for _, tc := range []struct {
		name, protocol, dest, wantHost, wantSNI string
		wantPort                                int32
		ok                                      bool
	}{
		{name: "xray host port", protocol: "xray", dest: "cdn.example:8443", wantHost: "cdn.example", wantPort: 8443, wantSNI: "cdn.example", ok: true},
		{name: "fallback sni", protocol: "xray", dest: "cdn.example", wantHost: "cdn.example", wantPort: 443, wantSNI: "sni.example", ok: true},
		{name: "bracket ipv6", protocol: "xray", dest: "[2001:db8::1]:443", wantHost: "[2001:db8::1]", wantPort: 443, wantSNI: "[2001:db8::1]", ok: true},
		{name: "bare ipv6", protocol: "xray", dest: "2001:db8::1", wantHost: "2001:db8::1", wantPort: 443, wantSNI: "2001:db8::1", ok: true},
		{name: "non xray", protocol: "naive", dest: "cdn.example:443", ok: false},
		{name: "credentials refused", protocol: "xray", dest: "user:pass@cdn.example:443", ok: false},
		{name: "scheme refused", protocol: "xray", dest: "https://cdn.example:443", ok: false},
		{name: "bad brackets", protocol: "xray", dest: "[2001:db8::1", ok: false},
		{name: "bracket hostname refused", protocol: "xray", dest: "[wrong]:443", ok: false},
		{name: "bracket ipv4 refused", protocol: "xray", dest: "[127.0.0.1]:443", ok: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serverNames := []string(nil)
			if tc.name == "fallback sni" {
				serverNames = []string{"sni.example"}
			}
			got, ok := ProjectProfileConnectDest(ProfileConnectProjection{Protocol: tc.protocol, RealityDest: tc.dest, RealityServerNames: serverNames})
			if ok != tc.ok {
				t.Fatalf("ok=%v want %v target=%#v", ok, tc.ok, got)
			}
			if !ok {
				return
			}
			if got.Endpoint != tc.wantHost || got.Port != tc.wantPort || got.SNI != tc.wantSNI || got.Kind != "dest" || got.Probe != "tls" || got.BindingID != "reality-dest" {
				t.Fatalf("target=%#v", got)
			}
		})
	}
}

func TestProjectProfileConnectDestDoesNotCopyCredentials(t *testing.T) {
	got, ok := ProjectProfileConnectDest(ProfileConnectProjection{Protocol: "xray", RealityDest: "user@cdn.example:443"})
	if ok || got.Endpoint != "" || got.SNI != "" {
		t.Fatalf("credential-bearing target=%#v ok=%v", got, ok)
	}
}
