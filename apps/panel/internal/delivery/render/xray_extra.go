package render

import (
	"bytes"
	"encoding/base64"
	"strconv"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

// Field order matters: VMess encodes the v2rayN JSON itself into the share link.
type vmessPayload struct {
	Version     string  `json:"v"`
	Name        string  `json:"ps"`
	Address     string  `json:"add"`
	Port        string  `json:"port"`
	ID          string  `json:"id"`
	AlterID     string  `json:"aid"`
	Cipher      string  `json:"scy"`
	Network     string  `json:"net"`
	HeaderType  string  `json:"type"`
	Host        string  `json:"host"`
	Path        string  `json:"path"`
	TLS         string  `json:"tls"`
	SNI         string  `json:"sni,omitempty"`
	Fingerprint string  `json:"fp,omitempty"`
	ALPN        *string `json:"alpn,omitempty"`
}

// VMessLink builds the raw/plain link with the final display name inside ps.
// A nil XHTTP mode means auto. An explicit empty string remains empty.
func VMessLink(link RealityLink, xhttpMode *string) string {
	if link.UUID == "" {
		return ""
	}
	p := vmessPayload{
		Version: "2", Name: link.Name, Address: link.Host, Port: strconv.Itoa(link.Port),
		ID: link.UUID, AlterID: "0", Cipher: "auto", Network: link.NetworkName(), HeaderType: "none",
	}
	switch p.Network {
	case "raw":
		p.Network = "tcp"
	case "ws", "httpupgrade", "xhttp":
		p.Host, p.Path = link.HostHeader, link.Path
		if p.Network == "xhttp" {
			p.HeaderType = "auto"
			if xhttpMode != nil {
				p.HeaderType = *xhttpMode
			}
		}
	case "grpc":
		p.Path = link.ServiceName
	case "", "tcp", "kcp", "xhttp-mode":
		// transportColumn accepts these stored names. The URI retains them.
	default:
		return ""
	}
	if link.SecurityLayer == "tls" {
		p.TLS, p.SNI = "tls", link.SNI
		if link.Fingerprint != nil {
			p.Fingerprint = *link.Fingerprint
		}
		if len(link.ALPN) > 0 {
			alpn := strings.Join(link.ALPN, ",")
			p.ALPN = &alpn
		}
	}
	body, err := httpjson.Marshal(p)
	if err != nil {
		return ""
	}
	if bytes.Contains(body, []byte(`\u202`)) {
		// JSON.stringify emits U+2028/U+2029 literally. Consume escaped
		// backslashes in pairs so a literal six-character escape stays text.
		unescape := strings.NewReplacer(`\\`, `\\`, `\u2028`, "\u2028", `\u2029`, "\u2029")
		body = []byte(unescape.Replace(string(body)))
	}
	return "vmess://" + base64.StdEncoding.EncodeToString(body)
}

// PlainProxyLink builds the one client URI raw/plain carries for an Xray SOCKS
// or HTTP inbound. The upstream subscription uses the user's Xray UUID as password.
func PlainProxyLink(kind, username, password, host string, port int, name string) string {
	if password == "" {
		return ""
	}
	var auth string
	switch kind {
	case "socks":
		auth = base64.StdEncoding.EncodeToString([]byte(username + ":" + password))
	case "http":
		auth = EncodeURIComponent(username) + ":" + EncodeURIComponent(password)
	default:
		return ""
	}
	return kind + "://" + auth + "@" + hostPort(host, port) + "#" + EncodeURIComponent(name)
}
