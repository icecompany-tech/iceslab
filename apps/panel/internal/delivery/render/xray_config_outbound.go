package render

import "errors"

func xrayProxy(e ConfigEndpoint, tag string, fragment bool) frameObject {
	link := e.Link
	server := frameObject{{"address", link.Host}, {"port", link.Port}}
	protocol := e.Subprotocol
	if protocol == "socks" || protocol == "http" {
		server.set("users", []any{frameObject{{"user", e.Username}, {"pass", e.Password}}})
		return frameObject{{"tag", tag}, {"protocol", protocol}, {"settings", frameObject{{"servers", []any{server}}}}}
	}
	security := link.SecurityLayer
	if security == "" || security == "default" {
		security = "reality"
	}
	serverList := "vnext"
	switch protocol {
	case "trojan":
		serverList = "servers"
		server.set("password", link.UUID)
	case "vmess":
		server.set("users", []any{frameObject{{"id", link.UUID}, {"security", "auto"}, {"alterId", 0}}})
	default:
		protocol = "vless"
		user := frameObject{{"id", link.UUID}, {"encryption", "none"}}
		if security != "none" && link.Flow != nil && *link.Flow != "" {
			user.set("flow", *link.Flow)
		}
		server.set("users", []any{user})
	}
	network := link.NetworkName()
	stream := frameObject{{"network", network}, {"security", security}}
	if security == "reality" || security == "tls" {
		var tls frameObject
		if security == "reality" {
			tls = frameObject{{"publicKey", link.PublicKey}, {"shortId", link.ShortID}}
		}
		tls.set("serverName", link.SNI)
		if link.Fingerprint != nil {
			tls.set("fingerprint", *link.Fingerprint)
		}
		if security == "reality" {
			tls.set("show", false)
			tls.set("spiderX", "")
			stream.set("realitySettings", tls)
		} else {
			if len(link.ALPN) > 0 {
				tls.set("alpn", link.ALPN)
			}
			if link.AllowInsecure {
				tls.set("allowInsecure", true)
			}
			stream.set("tlsSettings", tls)
		}
	}
	switch network {
	case "ws", "httpupgrade", "xhttp":
		var transport frameObject
		if link.Path != "" {
			transport.set("path", link.Path)
		}
		if link.HostHeader != "" {
			if network == "ws" {
				transport.set("headers", frameObject{{"Host", link.HostHeader}})
			} else {
				transport.set("host", link.HostHeader)
			}
		}
		if network == "xhttp" {
			mode := link.XHTTPMode
			if e.XHTTPMode != nil {
				mode = *e.XHTTPMode
			} else if mode == "" {
				mode = "auto"
			}
			transport.set("mode", mode)
		}
		stream.set(network+"Settings", transport)
	case "grpc":
		stream.set("grpcSettings", frameObject{{"serviceName", link.ServiceName}})
	case "kcp":
		// New Xray versions reject even a no-op legacy header.
		stream.set("kcpSettings", frameObject{})
	}
	if fragment {
		stream.set("sockopt", frameObject{{"dialerProxy", "fragment"}})
	}
	return frameObject{{"tag", tag}, {"protocol", protocol}, {"settings", frameObject{{serverList, []any{server}}}}, {"streamSettings", stream}}
}

func xrayHysteria(e ConfigEndpoint, tag string) (frameObject, error) {
	settings := frameObject{{"version", 2}, {"auth", e.Password}}
	if e.XrayUpMbps != "" {
		settings.set("up", e.XrayUpMbps+"mbps")
	}
	if e.XrayDownMbps != "" {
		settings.set("down", e.XrayDownMbps+"mbps")
	}
	tls := frameObject{{"serverName", e.Link.Host}}
	if e.Hysteria != nil && e.Hysteria.PinSHA256 != "" {
		if e.CertServerName == "" {
			return nil, errors.New("xray: incomplete Hysteria certificate pin")
		}
		tls = frameObject{{"serverName", e.CertServerName}, {"pinnedPeerCertSha256", e.Hysteria.PinSHA256}}
	}
	return frameObject{
		{"tag", tag}, {"protocol", "hysteria"},
		{"settings", frameObject{{"version", 2}, {"address", e.Link.Host}, {"port", e.Link.Port}}},
		{"streamSettings", frameObject{{"network", "hysteria"}, {"security", "tls"}, {"tlsSettings", tls}, {"hysteriaSettings", settings}}},
	}, nil
}

// All generated peer tags begin with "proxy-", so "fragment" is available
// independent of node names, route labels and collisions between peer IDs.
func xrayFragment() frameObject {
	return frameObject{
		{"tag", "fragment"}, {"protocol", "freedom"},
		{"settings", frameObject{{"fragment", frameObject{{"packets", "tlshello"}, {"length", "100-200"}, {"interval", "10-20"}}}}},
	}
}
