package render

import (
	"strconv"
	"strings"
	"unicode"
)

// BuildSurge emits lines for the Surge [Proxy] section.
func BuildSurge(endpoints []ConfigEndpoint) (string, error) {
	return buildProxyLines(endpoints, "surge", surgeLine), nil
}

// BuildQuantumultX emits server_local lines for Quantumult X.
func BuildQuantumultX(endpoints []ConfigEndpoint) (string, error) {
	return buildProxyLines(endpoints, "quantumultx", quantumultXLine), nil
}

// BuildLoon emits lines for the Loon proxy list.
func BuildLoon(endpoints []ConfigEndpoint) (string, error) {
	return buildProxyLines(endpoints, "loon", loonLine), nil
}

var proxyNamePunctuation = strings.NewReplacer(",", "-", "=", "-")

func buildProxyLines(endpoints []ConfigEndpoint, format string, line func(ConfigEndpoint, string, string) string) string {
	var out strings.Builder
	for _, e := range endpoints {
		if e.Protocol == "xray" && !e.TransportServed(format) {
			continue
		}
		name := strings.TrimFunc(proxyNamePunctuation.Replace(e.Link.Name), func(r rune) bool {
			// ECMAScript String.trim includes BOM and excludes NEXT LINE.
			return r == '\uFEFF' || (r != '\u0085' && unicode.IsSpace(r))
		})
		if row := line(e, name, strconv.Itoa(e.Link.Port)); row != "" {
			out.WriteString(row)
			out.WriteByte('\n')
		}
	}
	return out.String()
}

func wsPath(e ConfigEndpoint) string {
	if e.PathSet || e.Link.Path != "" {
		return e.Link.Path
	}
	return "/"
}

func wsHost(e ConfigEndpoint, fallback string) string {
	if e.HostHeaderSet || e.Link.HostHeader != "" {
		return e.Link.HostHeader
	}
	return fallback
}

func surgeLine(e ConfigEndpoint, name, port string) string {
	l := e.Link
	switch e.Protocol {
	case "shadowsocks":
		return name + " = ss, " + l.Host + ", " + port + ", encrypt-method=" + e.Method + ", password=" + e.Password + ", udp-relay=true"
	case "hysteria":
		parts := []string{name + " = hysteria2", l.Host, port, "password=" + e.Password}
		h := e.Hysteria
		if h != nil && h.DownMbps != "" {
			parts = append(parts, "download-bandwidth="+h.DownMbps)
		}
		if h != nil && h.ObfsPassword != "" {
			parts = append(parts, "salamander-password="+h.ObfsPassword)
		}
		ports := e.SurgePortRange
		if ports == "" && e.PortStart != "" && e.PortStart != "0" && e.PortEnd != "" && e.PortEnd != "0" {
			ports = e.PortStart + "-" + e.PortEnd
		}
		if ports != "" {
			parts = append(parts, "port-hopping="+ports)
		}
		if h != nil && h.PinSHA256 != "" {
			parts = append(parts, "server-cert-fingerprint-sha256="+h.PinSHA256)
		}
		return strings.Join(parts, ", ")
	case "xray":
		parts := []string{name + " = " + e.Subprotocol, l.Host, port}
		if e.Subprotocol == "vmess" {
			parts = append(parts, "username="+l.UUID, "vmess-aead=true")
			if l.SecurityLayer == "tls" {
				parts = append(parts, "tls=true")
			}
		} else {
			parts = append(parts, "password="+l.UUID)
		}
		if l.SecurityLayer == "tls" {
			parts = append(parts, "sni="+l.SNI)
		}
		if l.NetworkName() == "ws" {
			parts = append(parts, "ws=true", "ws-path="+wsPath(e))
			if l.HostHeader != "" {
				parts = append(parts, "ws-headers=Host:"+l.HostHeader)
			}
		}
		if l.AllowInsecure {
			parts = append(parts, "skip-cert-verify=true")
		}
		return strings.Join(parts, ", ")
	default:
		return ""
	}
}

func quantumultXLine(e ConfigEndpoint, name, port string) string {
	l := e.Link
	address := l.Host + ":" + port
	switch e.Protocol {
	case "shadowsocks":
		return "shadowsocks=" + address + ", method=" + e.Method + ", password=" + e.Password + ", udp-relay=true, tag=" + name
	case "xray":
		sub := e.Subprotocol
		if sub == "" {
			sub = "vless"
		}
		ws := l.NetworkName() == "ws"
		tls := l.SecurityLayer != "none"
		parts := []string{sub + "=" + address}
		if sub != "trojan" {
			parts = append(parts, "method=none")
		}
		parts = append(parts, "password="+l.UUID)
		switch {
		case ws:
			obfs, host := "ws", wsHost(e, l.Host)
			if tls {
				obfs, host = "wss", l.SNI
			}
			parts = append(parts, "obfs="+obfs, "obfs-host="+host, "obfs-uri="+wsPath(e))
		case sub == "trojan":
			parts = append(parts, "over-tls=true", "tls-host="+l.SNI)
		case tls:
			parts = append(parts, "obfs=over-tls", "obfs-host="+l.SNI)
		}
		if l.SecurityLayer == "" || l.SecurityLayer == "default" {
			parts = append(parts, "reality-base64-pubkey="+l.PublicKey, "reality-hex-shortid="+l.ShortID)
		}
		if sub == "vless" && tls && !ws && l.Flow != nil && *l.Flow != "" {
			parts = append(parts, "vless-flow="+*l.Flow)
		}
		parts = append(parts, "udp-relay=true", "tag="+name)
		return strings.Join(parts, ", ")
	default:
		return ""
	}
}

func loonLine(e ConfigEndpoint, name, port string) string {
	l := e.Link
	address := "," + l.Host + "," + port
	switch e.Protocol {
	case "shadowsocks":
		return name + " = Shadowsocks" + address + "," + e.Method + ",\"" + e.Password + "\",udp=true"
	case "hysteria":
		parts := []string{name + " = Hysteria2" + address, "\"" + e.Password + "\""}
		h := e.Hysteria
		if h != nil && h.ObfsPassword != "" {
			parts = append(parts, "salamander-password="+h.ObfsPassword)
		}
		if e.PortStart != "" && e.PortEnd != "" {
			parts = append(parts, "server-ports=\""+e.PortStart+":"+e.PortEnd+"\"")
		}
		if h != nil && h.DownMbps != "" {
			parts = append(parts, "download-bandwidth="+h.DownMbps)
		}
		if h != nil && h.PinSHA256 != "" {
			parts = append(parts, "skip-cert-verify=false", "tls-cert-sha256="+h.PinSHA256)
		}
		return strings.Join(parts, ",")
	case "xray":
		var fields []string
		switch e.Subprotocol {
		case "vmess":
			fields = []string{name + " = VMess" + address, "auto"}
		case "trojan":
			fields = []string{name + " = Trojan" + address}
		default:
			fields = []string{name + " = VLESS" + address}
		}
		fields = append(fields, "\""+l.UUID+"\"")
		ws := l.NetworkName() == "ws"
		tls := l.SecurityLayer != "none"
		if ws {
			host := l.Host
			if tls {
				host = l.SNI
			}
			fields = append(fields, "transport=ws", "path="+wsPath(e), "host="+wsHost(e, host))
		} else if e.Subprotocol != "trojan" {
			fields = append(fields, "transport=tcp")
		}
		if e.Subprotocol == "" || e.Subprotocol == "vless" {
			if !ws && l.Flow != nil && *l.Flow != "" {
				fields = append(fields, "flow="+*l.Flow)
			}
			if l.SecurityLayer == "" || l.SecurityLayer == "default" {
				fields = append(fields, "public-key=\""+l.PublicKey+"\"", "short-id="+l.ShortID)
			}
		}
		if tls {
			if e.Subprotocol != "trojan" {
				fields = append(fields, "over-tls=true")
			}
			fields = append(fields, "sni="+l.SNI)
		}
		return strings.Join(fields, ",")
	default:
		return ""
	}
}
