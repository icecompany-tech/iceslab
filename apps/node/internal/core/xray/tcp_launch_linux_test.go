//go:build linux

package xray

import (
	"encoding/binary"
	"encoding/json"
	"net/netip"
	"testing"
)

func TestXrayTCPLaunchCheckClassifiesFinalInbounds(t *testing.T) {
	for _, tc := range []struct {
		name      string
		blob      []byte
		wantCheck bool
		wantErr   bool
	}{
		{
			name: "sockopt absent leaves check inactive",
			blob: []byte(`{"inbounds":[{"listen":"not-an-address","port":0,"protocol":"vless","streamSettings":{"network":"raw"}}]}`),
		},
		{
			name: "UDP-only shadowsocks does not require TCP",
			blob: []byte(`{"inbounds":[{"listen":"127.0.0.1","port":443,"protocol":"shadowsocks","settings":{"network":"udp"},"streamSettings":{"network":"raw","sockopt":{"tcpUserTimeout":3000}}}]}`),
		},
		{
			name: "KCP does not require TCP",
			blob: []byte(`{"inbounds":[{"listen":"127.0.0.1","port":443,"protocol":"vless","streamSettings":{"network":"kcp","sockopt":{"tcpUserTimeout":3000}}}]}`),
		},
		{
			name: "Unix socket does not require TCP",
			blob: []byte(`{"inbounds":[{"listen":"/run/xray.sock","port":443,"protocol":"vless","streamSettings":{"network":"raw","sockopt":{"tcpUserTimeout":3000}}}]}`),
		},
		{
			name:      "TCP parameters require a check",
			blob:      []byte(`{"inbounds":[{"listen":"127.0.0.1","port":443,"protocol":"vless","streamSettings":{"network":"raw","sockopt":{"tcpUserTimeout":3000}}}]}`),
			wantCheck: true,
		},
		{
			name:      "API without options does not block TCP",
			blob:      []byte(`{"inbounds":[{"listen":"127.0.0.1","port":8080,"protocol":"dokodemo-door","streamSettings":{"network":"tcp"}},{"listen":"127.0.0.1","port":443,"protocol":"vless","streamSettings":{"network":"raw","sockopt":{"tcpKeepAliveIdle":2}}}]}`),
			wantCheck: true,
		},
		{
			name:      "unknown geometry without options does not block TCP",
			blob:      []byte(`{"inbounds":[{"listen":"127.0.0.1","port":8080,"protocol":"vless","streamSettings":{"network":"unknown"}},{"listen":"127.0.0.1","port":443,"protocol":"vless","streamSettings":{"network":"raw","sockopt":{"tcpKeepAliveIdle":2}}}]}`),
			wantCheck: true,
		},
		{
			name:    "duplicate TCP endpoint is rejected",
			blob:    []byte(`{"inbounds":[{"listen":"0.0.0.0","port":443,"protocol":"vless","streamSettings":{"network":"raw","sockopt":{"tcpUserTimeout":3000}}},{"listen":"0.0.0.0","port":443,"protocol":"vless","streamSettings":{"network":"raw","sockopt":{"tcpKeepAliveIdle":2}}}]}`),
			wantErr: true,
		},
		{
			name:    "unknown stream network is rejected",
			blob:    []byte(`{"inbounds":[{"listen":"127.0.0.1","port":443,"protocol":"vless","streamSettings":{"network":"unknown","sockopt":{"tcpUserTimeout":3000}}}]}`),
			wantErr: true,
		},
		{
			name:    "invalid port is rejected",
			blob:    []byte(`{"inbounds":[{"listen":"127.0.0.1","port":65536,"protocol":"vless","streamSettings":{"network":"raw","sockopt":{"tcpUserTimeout":3000}}}]}`),
			wantErr: true,
		},
		{
			name:      "wildcard IPv4 is accepted",
			blob:      []byte(`{"inbounds":[{"listen":"0.0.0.0","port":443,"protocol":"vless","streamSettings":{"network":"raw","sockopt":{"tcpUserTimeout":3000}}}]}`),
			wantCheck: true,
		},
		{
			name:      "IPv6 is accepted",
			blob:      []byte(`{"inbounds":[{"listen":"2001:db8::1","port":"443","protocol":"vless","streamSettings":{"network":"raw","sockopt":{"tcpUserTimeout":3000}}}]}`),
			wantCheck: true,
		},
		{
			name:      "IPv4-mapped address is accepted",
			blob:      []byte(`{"inbounds":[{"listen":"::ffff:192.0.2.1","port":8443,"protocol":"vless","streamSettings":{"network":"raw","sockopt":{"tcpUserTimeout":3000}}}]}`),
			wantCheck: true,
		},
		{
			name:    "zoned IPv6 address is rejected",
			blob:    []byte(`{"inbounds":[{"listen":"fe80::1%eth0","port":443,"protocol":"vless","streamSettings":{"network":"raw","sockopt":{"tcpUserTimeout":3000}}}]}`),
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check, err := xrayTCPLaunchCheck(tc.blob)
			if tc.wantErr {
				if err != errXrayTCPGeometry || check != nil {
					t.Fatal("invalid TCP geometry was accepted")
				}
				return
			}
			if err != nil {
				t.Fatal("valid TCP classification failed")
			}
			if (check != nil) != tc.wantCheck {
				t.Fatal("unexpected TCP launch check classification")
			}
		})
	}
}

func TestXrayTCPLaunchEndpointAndProcfsKeys(t *testing.T) {
	for _, tc := range []struct {
		name    string
		listen  string
		port    string
		want    netip.AddrPort
		wantKey string
		wantErr bool
	}{
		{name: "default wildcard", port: "443", want: netip.MustParseAddrPort("0.0.0.0:443"), wantKey: nativeTCPKeyExpected(t, "00000000:01BB", "00000000:01BB")},
		{name: "IPv4", listen: "127.0.0.1", port: "8080", want: netip.MustParseAddrPort("127.0.0.1:8080"), wantKey: nativeTCPKeyExpected(t, "0100007F:1F90", "7F000001:1F90")},
		{name: "IPv6", listen: "2001:db8::1", port: `"443"`, want: netip.MustParseAddrPort("[2001:db8::1]:443"), wantKey: nativeTCPKeyExpected(t, "B80D0120000000000000000001000000:01BB", "20010DB8000000000000000000000001:01BB")},
		{name: "mapped IPv4", listen: "::ffff:192.0.2.1", port: "8443", want: netip.MustParseAddrPort("192.0.2.1:8443"), wantKey: nativeTCPKeyExpected(t, "010200C0:20FB", "C0000201:20FB")},
		{name: "zero port", listen: "127.0.0.1", port: "0", wantErr: true},
		{name: "out of range port", listen: "127.0.0.1", port: "65536", wantErr: true},
		{name: "invalid port", listen: "127.0.0.1", port: "port", wantErr: true},
		{name: "zoned IPv6", listen: "fe80::1%eth0", port: "443", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := xrayLaunchInbound{Listen: tc.listen, Port: json.RawMessage(tc.port)}
			got, err := in.tcpEndpoint()
			if tc.wantErr {
				if err != errXrayTCPGeometry {
					t.Fatal("invalid endpoint was accepted")
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatal("endpoint normalization changed")
			}
			if xrayProcTCPKey(got) != tc.wantKey {
				t.Fatal("procfs TCP key changed")
			}
		})
	}
}

func nativeTCPKeyExpected(t *testing.T, little, big string) string {
	t.Helper()
	switch binary.NativeEndian.Uint16([]byte{1, 0}) {
	case 1:
		return little
	case 256:
		return big
	default:
		t.Fatal("unexpected native byte order")
		return ""
	}
}
