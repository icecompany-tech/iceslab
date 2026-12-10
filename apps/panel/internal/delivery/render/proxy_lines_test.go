package render

import (
	"strings"
	"testing"
)

func TestProxyLinesFastifyBytes(t *testing.T) {
	ss := ConfigEndpoint{Protocol: "shadowsocks", Method: "2022-blake3-aes-128-gcm", Password: "ss-pass",
		Link: RealityLink{Name: "\ufeff eu,=1\u3000", Host: "ss.example", Port: 8388}}
	hy := ConfigEndpoint{Protocol: "hysteria", Password: "hy-pass", Hysteria: &HysteriaOptions{
		ObfsPassword: "salt", DownMbps: "100", PinSHA256: "synthetic-pin"},
		PortStart: "20000", PortEnd: "50000", Link: RealityLink{Name: "eu-2", Host: "hy.example", Port: 8443}}
	ws, flow := "ws", "xtls-rprx-vision"
	vless := ConfigEndpoint{Protocol: "xray", Link: RealityLink{Name: "route A", Host: "v.example", Port: 443,
		UUID: "id-a", SNI: "sni.example", Flow: &flow, PublicKey: "pub", ShortID: "ab"}}
	trojan := vless
	trojan.Subprotocol, trojan.Link.Name, trojan.Link.Network, trojan.Link.SecurityLayer = "trojan", "route A", &ws, "tls"
	trojan.Link.Path, trojan.Link.HostHeader, trojan.Link.AllowInsecure = "/x", "cdn.example", true
	vmess := trojan
	vmess.Subprotocol, vmess.Link.SecurityLayer = "vmess", "none"
	unsupported := []ConfigEndpoint{{Protocol: "anytls"}, {Protocol: "xray", Subprotocol: "http"}, {Protocol: "xray", Subprotocol: "socks"}}
	endpoints := append([]ConfigEndpoint{ss, hy, vless, trojan, vmess}, unsupported...)

	for _, tc := range []struct {
		name  string
		build func([]ConfigEndpoint) (string, error)
		lines []string
	}{
		{"Surge", BuildSurge, []string{
			"eu--1 = ss, ss.example, 8388, encrypt-method=2022-blake3-aes-128-gcm, password=ss-pass, udp-relay=true",
			"eu-2 = hysteria2, hy.example, 8443, password=hy-pass, download-bandwidth=100, salamander-password=salt, port-hopping=20000-50000, server-cert-fingerprint-sha256=synthetic-pin",
			"route A = trojan, v.example, 443, password=id-a, sni=sni.example, ws=true, ws-path=/x, ws-headers=Host:cdn.example, skip-cert-verify=true",
			"route A = vmess, v.example, 443, username=id-a, vmess-aead=true, ws=true, ws-path=/x, ws-headers=Host:cdn.example, skip-cert-verify=true",
		}},
		{"QuantumultX", BuildQuantumultX, []string{
			"shadowsocks=ss.example:8388, method=2022-blake3-aes-128-gcm, password=ss-pass, udp-relay=true, tag=eu--1",
			"vless=v.example:443, method=none, password=id-a, obfs=over-tls, obfs-host=sni.example, reality-base64-pubkey=pub, reality-hex-shortid=ab, vless-flow=xtls-rprx-vision, udp-relay=true, tag=route A",
			"trojan=v.example:443, password=id-a, obfs=wss, obfs-host=sni.example, obfs-uri=/x, udp-relay=true, tag=route A",
			"vmess=v.example:443, method=none, password=id-a, obfs=ws, obfs-host=cdn.example, obfs-uri=/x, udp-relay=true, tag=route A",
		}},
		{"Loon", BuildLoon, []string{
			"eu--1 = Shadowsocks,ss.example,8388,2022-blake3-aes-128-gcm,\"ss-pass\",udp=true",
			"eu-2 = Hysteria2,hy.example,8443,\"hy-pass\",salamander-password=salt,server-ports=\"20000:50000\",download-bandwidth=100,skip-cert-verify=false,tls-cert-sha256=synthetic-pin",
			"route A = VLESS,v.example,443,\"id-a\",transport=tcp,flow=xtls-rprx-vision,public-key=\"pub\",short-id=ab,over-tls=true,sni=sni.example",
			"route A = Trojan,v.example,443,\"id-a\",transport=ws,path=/x,host=cdn.example,sni=sni.example",
			"route A = VMess,v.example,443,auto,\"id-a\",transport=ws,path=/x,host=cdn.example",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := strings.Join(tc.lines, "\n") + "\n"
			if got, err := tc.build(endpoints); err != nil || got != want {
				t.Fatalf("body differs: err=%v\nwant %q\n got %q", err, want, got)
			}
			for _, empty := range [][]ConfigEndpoint{nil, unsupported} {
				if got, err := tc.build(empty); err != nil || got != "" {
					t.Fatalf("empty selection returned %q, %v", got, err)
				}
			}
		})
	}
}

func TestProxyLineTransportMatrix(t *testing.T) {
	// Each raw/ws cell lists the accepted security layers in REALITY/TLS/none order.
	for _, format := range []struct {
		name    string
		build   func([]ConfigEndpoint) (string, error)
		raw, ws [3]string // VLESS, VMess, Trojan
	}{
		{"surge", BuildSurge, [3]string{"000", "011", "011"}, [3]string{"000", "011", "011"}},
		{"quantumultx", BuildQuantumultX, [3]string{"111", "111", "111"}, [3]string{"011", "011", "010"}},
		{"loon", BuildLoon, [3]string{"111", "111", "111"}, [3]string{"111", "111", "111"}},
	} {
		for i, sub := range []string{"vless", "vmess", "trojan"} {
			for j, sec := range []string{"default", "tls", "none"} {
				for _, net := range []string{"raw", "tcp", "", "ws", "grpc", "httpupgrade", "xhttp", "xhttp-mode", "kcp", "unknown"} {
					e := ConfigEndpoint{Protocol: "xray", Subprotocol: sub, Link: RealityLink{Network: &net, SecurityLayer: sec}}
					raw := net == "raw" || net == "tcp" || net == ""
					want := raw && format.raw[i][j] == '1' || net == "ws" && format.ws[i][j] == '1'
					body, err := format.build([]ConfigEndpoint{e})
					if err != nil || (body != "") != want || e.TransportServed(format.name) != want {
						t.Errorf("%s/%s/%s/%s: emitted=%t, err=%v, want %t", format.name, sub, net, sec, body != "", err, want)
					}
				}
			}
		}
	}
}

func TestProxyLineOptionalValues(t *testing.T) {
	ws := "ws"
	e := ConfigEndpoint{Protocol: "xray", Subprotocol: "vmess", Link: RealityLink{
		Host: "h", Network: &ws, SecurityLayer: "none"}}
	for _, present := range []bool{false, true} {
		e.PathSet, e.HostHeaderSet = present, present
		path, host := "/", "h"
		if present {
			path, host = "", ""
		}
		rows := []ConfigEndpoint{e}
		surge, _ := BuildSurge(rows)
		qx, _ := BuildQuantumultX(rows)
		loon, _ := BuildLoon(rows)
		if !strings.HasSuffix(surge, "ws=true, ws-path="+path+"\n") ||
			!strings.Contains(qx, "obfs-host="+host+", obfs-uri="+path+",") ||
			!strings.HasSuffix(loon, "transport=ws,path="+path+",host="+host+"\n") {
			t.Fatalf("explicit empty %t: %q / %q / %q", present, surge, qx, loon)
		}
	}
	e = ConfigEndpoint{Protocol: "hysteria", PortStart: "0", PortEnd: "3"}
	rows := []ConfigEndpoint{e}
	surge, _ := BuildSurge(rows)
	loon, _ := BuildLoon(rows)
	if strings.Contains(surge, "port-hopping") || !strings.Contains(loon, "server-ports=\"0:3\"") {
		t.Fatalf("numeric zero: %q / %q", surge, loon)
	}
	rows[0].PortStart, rows[0].SurgePortRange = "", "0-3" // legacy string "0" and numeric 3
	surge, _ = BuildSurge(rows)
	loon, _ = BuildLoon(rows)
	if !strings.Contains(surge, "port-hopping=0-3") || strings.Contains(loon, "server-ports") {
		t.Fatalf("string zero: %q / %q", surge, loon)
	}
}
