package render

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// BuildSingbox fills the selected frame with this subscriber's endpoints.
// A nil frame uses the built-in Default and its optional URL-test bundle.
func BuildSingbox(endpoints []ConfigEndpoint, opts ConfigOptions) (string, error) {
	tagOf := newConfigTagger()
	var outbounds []any
	var tags []string
	for _, e := range endpoints {
		if e.Protocol == "hysteria" && e.Hysteria != nil && e.Hysteria.PinSHA256 != "" && (strings.TrimSpace(e.CertPEM) == "" || e.CertServerName == "") {
			return "", errors.New("sing-box: incomplete Hysteria certificate pin")
		}
		base := e.Link.Name + "-" + e.Protocol
		if e.RouteLabel != nil {
			base = *e.RouteLabel
		}
		tag := tagOf(e, base)
		rows := singboxOutbounds(e, tag)
		if len(rows) > 0 {
			tags = append(tags, tag)
			outbounds = append(outbounds, rows...)
		}
	}
	if opts.Frame != nil {
		return fillSingboxFrame(opts.Frame, outbounds, tags, opts.EffectiveRules())
	}
	final, proxy := "direct", ""
	if len(tags) > 0 {
		if opts.Bundle == "url-test" {
			proxy = "Auto-URLTest"
			outbounds = append(outbounds, struct {
				Type      string   `json:"type"`
				Tag       string   `json:"tag"`
				Outbounds []string `json:"outbounds"`
				URL       string   `json:"url"`
				Interval  string   `json:"interval"`
				Tolerance int      `json:"tolerance"`
			}{"urltest", proxy, tags, "https://www.gstatic.com/generate_204", "300s", 50})
		} else {
			proxy = "Auto"
			outbounds = append(outbounds, struct {
				Type      string   `json:"type"`
				Tag       string   `json:"tag"`
				Outbounds []string `json:"outbounds"`
				Default   string   `json:"default"`
			}{"selector", proxy, append(tags, "direct"), tags[0]})
		}
		final = proxy
	}
	outbounds = append(outbounds, json.RawMessage(`{"type":"direct","tag":"direct"}`))
	rules, sets := singboxDeviceRoute(opts.EffectiveRules(), proxy)
	doc := struct {
		Log       json.RawMessage `json:"log"`
		Inbounds  json.RawMessage `json:"inbounds"`
		Outbounds []any           `json:"outbounds"`
		Route     singboxRoute    `json:"route"`
	}{
		Log:       json.RawMessage(`{"level":"info","timestamp":true}`),
		Inbounds:  json.RawMessage(`[{"type":"tun","tag":"tun-in","address":["172.18.0.1/30","fdfe:dcba:9876::1/126"],"auto_route":true,"strict_route":false,"stack":"mixed"}]`),
		Outbounds: outbounds,
		Route:     singboxRoute{Rules: rules, RuleSets: sets, Final: final, AutoDetect: true},
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return "", fmt.Errorf("encode sing-box subscription: %w", err)
	}
	return singboxJSONText(buf.String()), nil
}

func singboxJSONText(out string) string {
	if strings.Contains(out, `\u202`) {
		// JSON.stringify leaves these separators literal; a doubled slash
		// starts a literal escape in a user string and must remain doubled.
		out = strings.NewReplacer(`\\`, `\\`, `\u2028`, "\u2028", `\u2029`, "\u2029").Replace(out)
	}
	return out
}

type singboxServer struct {
	Tag        string `json:"tag"`
	Server     string `json:"server"`
	ServerPort int    `json:"server_port"`
}

type singboxUTLS struct {
	Enabled     bool   `json:"enabled"`
	Fingerprint string `json:"fingerprint"`
}

type singboxReality struct {
	Enabled   bool   `json:"enabled"`
	PublicKey string `json:"public_key"`
	ShortID   string `json:"short_id"`
}

type singboxTLS struct {
	Enabled     bool            `json:"enabled"`
	ServerName  string          `json:"server_name"`
	UTLS        *singboxUTLS    `json:"utls,omitempty"`
	Reality     *singboxReality `json:"reality,omitempty"`
	Certificate []string        `json:"certificate,omitempty"`
	ALPN        []string        `json:"alpn,omitempty"`
	Insecure    bool            `json:"insecure,omitempty"`
}

type singboxPeer struct {
	Type string `json:"type"`
	singboxServer
	ServerPorts       []string        `json:"server_ports,omitempty"`
	Version           any             `json:"version,omitempty"` // "5" for SOCKS, 3 for ShadowTLS.
	Username          *string         `json:"username,omitempty"`
	Method            *string         `json:"method,omitempty"`
	UUID              *string         `json:"uuid,omitempty"`
	Password          string          `json:"password"`
	UpMbps            json.RawMessage `json:"up_mbps,omitempty"`
	DownMbps          json.RawMessage `json:"down_mbps,omitempty"`
	Obfs              *singboxObfs    `json:"obfs,omitempty"`
	CongestionControl string          `json:"congestion_control,omitempty"`
	UDPRelayMode      string          `json:"udp_relay_mode,omitempty"`
	Network           string          `json:"network,omitempty"`
	UDPOverTCP        *bool           `json:"udp_over_tcp,omitempty"`
	TLS               *singboxTLS     `json:"tls,omitempty"`
}

type singboxObfs struct {
	Type     string `json:"type"`
	Password any    `json:"password"`
}

func singboxOutbounds(e ConfigEndpoint, tag string) []any {
	server := singboxServer{tag, e.Link.Host, e.Link.Port}
	p := singboxPeer{Type: e.Protocol, singboxServer: server, Password: e.Password}
	udpOverTCP := false
	switch e.Protocol {
	case "xray":
		if e.Subprotocol != "socks" && e.Subprotocol != "http" {
			if !e.TransportServed("singbox") {
				return nil
			}
			return []any{singboxXray(e, server)}
		}
		p.Type, p.Username = e.Subprotocol, &e.Username
		if e.Subprotocol == "socks" {
			p.Version = "5"
		}
	case "hysteria":
		p.Type = "hysteria2"
		if e.PortStart != "" && e.PortEnd != "" {
			p.ServerPorts = []string{e.PortStart + ":" + e.PortEnd}
		}
		p.UpMbps, p.DownMbps = e.UpMbps, e.DownMbps
		if len(e.ObfsPassword) != 0 {
			p.Obfs = &singboxObfs{"salamander", e.ObfsPassword}
		} else if e.Hysteria != nil && e.Hysteria.ObfsPassword != "" {
			p.Obfs = &singboxObfs{"salamander", e.Hysteria.ObfsPassword}
		}
		p.TLS = &singboxTLS{Enabled: true, ServerName: e.Link.Host, ALPN: []string{"h3"}}
		if e.CertPEM != "" {
			p.TLS.ServerName = e.CertServerName
			pem := strings.ReplaceAll(strings.TrimSpace(e.CertPEM), "\r\n", "\n")
			p.TLS.Certificate = strings.Split(pem, "\n")
		}
	case "shadowsocks":
		p.Method, p.Network, p.UDPOverTCP = &e.Method, "tcp", &udpOverTCP
	case "tuic":
		p.UUID = &e.Link.UUID
		p.CongestionControl = e.CongestionControl
		if p.CongestionControl == "" {
			p.CongestionControl = "bbr"
		}
		p.UDPRelayMode = "native"
		p.TLS = &singboxTLS{Enabled: true, ServerName: e.ServerName, ALPN: []string{"h3"}, Insecure: true}
	case "anytls":
		p.TLS = &singboxTLS{Enabled: true, ServerName: e.ServerName, Insecure: true}
	case "shadowtls":
		p.Tag = tag + "-stls"
		p.Version = 3
		p.TLS = &singboxTLS{Enabled: true, ServerName: e.Handshake, UTLS: &singboxUTLS{true, "chrome"}}
		inner := struct {
			Type       string `json:"type"`
			Tag        string `json:"tag"`
			Method     string `json:"method"`
			Password   string `json:"password"`
			Detour     string `json:"detour"`
			Network    string `json:"network"`
			UDPOverTCP bool   `json:"udp_over_tcp"`
		}{"shadowsocks", tag, e.SSMethod, e.SSPassword, p.Tag, "tcp", false}
		return []any{inner, p}
	default:
		return nil
	}
	return []any{p}
}

type singboxTransport struct {
	Type        string            `json:"type"`
	Path        string            `json:"path,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Host        string            `json:"host,omitempty"`
	ServiceName *string           `json:"service_name,omitempty"`
}

type singboxXrayOutbound struct {
	Type     string  `json:"type"`
	Password *string `json:"password,omitempty"`
	UUID     *string `json:"uuid,omitempty"`
	Security string  `json:"security,omitempty"`
	AlterID  *int    `json:"alter_id,omitempty"`
	Flow     string  `json:"flow,omitempty"`
	singboxServer
	TLS       *singboxTLS       `json:"tls,omitempty"`
	Transport *singboxTransport `json:"transport,omitempty"`
}

func singboxXray(e ConfigEndpoint, server singboxServer) singboxXrayOutbound {
	link := e.Link
	p := singboxXrayOutbound{Type: e.Subprotocol, singboxServer: server}
	switch e.Subprotocol {
	case "trojan":
		p.Password = &link.UUID
	case "vmess":
		alterID := 0
		p.UUID, p.Security, p.AlterID = &link.UUID, "auto", &alterID
	default:
		p.Type, p.UUID = "vless", &link.UUID
		if link.SecurityLayer != "none" && link.Flow != nil {
			p.Flow = *link.Flow
		}
	}
	if link.SecurityLayer != "none" {
		utls := &singboxUTLS{Enabled: true}
		if link.Fingerprint != nil {
			utls.Fingerprint = *link.Fingerprint
		}
		p.TLS = &singboxTLS{Enabled: true, ServerName: link.SNI, UTLS: utls, ALPN: link.ALPN, Insecure: link.AllowInsecure}
		if link.SecurityLayer == "" || link.SecurityLayer == "default" {
			p.TLS.Reality = &singboxReality{true, link.PublicKey, link.ShortID}
		}
	}
	switch network := link.NetworkName(); network {
	case "ws":
		p.Transport = &singboxTransport{Type: network, Path: link.Path}
		if link.HostHeader != "" {
			p.Transport.Headers = map[string]string{"Host": link.HostHeader}
		}
	case "httpupgrade":
		p.Transport = &singboxTransport{Type: network, Path: link.Path, Host: link.HostHeader}
	case "grpc":
		p.Transport = &singboxTransport{Type: network, ServiceName: &link.ServiceName}
	}
	return p
}
