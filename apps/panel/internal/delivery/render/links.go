package render

import (
	"encoding/base64"
	"strconv"
	"strings"
)

// RealityLink is what a VLESS or Trojan link over REALITY (or TLS, or plain behind a
// CDN) carries; core-adapters/xray/uri.ts and trojan-uri.ts.
type RealityLink struct {
	// UUID for VLESS, Password for Trojan.
	UUID      string `json:"uuid"`
	Password  string `json:"password"`
	Host      string `json:"host"`
	Port      int    `json:"port"`
	PublicKey string `json:"publicKey"`
	ShortID   string `json:"shortId"`
	SNI       string `json:"sni"`
	// Flow and Fingerprint nil take the builder's default; "" is a value and means
	// none, as `??` treats it.
	Flow        *string  `json:"flow"`
	Fingerprint *string  `json:"fingerprint"`
	Name        string   `json:"name"`
	Network     *string  `json:"network"`
	Path        string   `json:"path"`
	HostHeader  string   `json:"hostHeader"`
	ServiceName string   `json:"serviceName"`
	XHTTPMode   string   `json:"xhttpMode"`
	ALPN        []string `json:"alpn"`
	// AllowInsecure writes allowInsecure=1.
	AllowInsecure bool `json:"allowInsecure"`
	// SecurityLayer: "" or "default" keeps REALITY, "tls" or "none" replace it.
	SecurityLayer string `json:"securityLayer"`
}

// NetworkName keeps an explicit empty legacy network distinct from the default.
func (o RealityLink) NetworkName() string {
	if o.Network == nil {
		return "raw"
	}
	return *o.Network
}

func (o RealityLink) security() string {
	switch o.SecurityLayer {
	case "tls":
		return "tls"
	case "none":
		return "none"
	default:
		return "reality"
	}
}

// tail writes the parameters VLESS and Trojan share after their first ones.
func (o RealityLink) tail(p *params, vision bool) {
	network, security := o.NetworkName(), o.security()
	if security == "reality" {
		p.set("pbk", o.PublicKey)
		p.set("sid", o.ShortID)
	}
	if security != "none" {
		p.set("sni", o.SNI)
		fp := "chrome"
		if o.Fingerprint != nil {
			fp = *o.Fingerprint
		}
		p.set("fp", fp)
	}
	if len(o.ALPN) > 0 {
		p.set("alpn", strings.Join(o.ALPN, ","))
	}
	if o.AllowInsecure {
		p.set("allowInsecure", "1")
	}
	if vision {
		flow := "xtls-rprx-vision"
		if o.Flow != nil {
			flow = *o.Flow
		}
		// Vision only with raw and xhttp: some clients refuse it on the others.
		if flow != "" && (network == "raw" || network == "xhttp") {
			p.set("flow", flow)
		}
	}
	if network == "ws" || network == "xhttp" || network == "httpupgrade" {
		if o.Path != "" {
			p.set("path", o.Path)
		}
		if o.HostHeader != "" {
			p.set("host", o.HostHeader)
		}
	}
	if network == "xhttp" && o.XHTTPMode != "" && o.XHTTPMode != "auto" {
		p.set("mode", o.XHTTPMode)
	}
	if network == "grpc" && o.ServiceName != "" {
		p.set("serviceName", o.ServiceName)
	}
	if network == "kcp" {
		p.set("headerType", "none")
	}
}

func hostPort(host string, port int) string { return host + ":" + strconv.Itoa(port) }

// VLESSLink is buildVlessRealityUri.
func VLESSLink(o RealityLink) string {
	p := newParams("type", o.NetworkName(), "security", o.security(), "encryption", "none")
	o.tail(p, true)
	return "vless://" + o.UUID + "@" + hostPort(o.Host, o.Port) + "?" + p.String() + "#" + EncodeURIComponent(o.Name)
}

// TrojanLink is buildTrojanRealityUri: no flow, no encryption, the password escaped.
func TrojanLink(o RealityLink) string {
	p := newParams("type", o.NetworkName(), "security", o.security())
	o.tail(p, false)
	return "trojan://" + EncodeURIComponent(o.Password) + "@" + hostPort(o.Host, o.Port) + "?" + p.String() + "#" + EncodeURIComponent(o.Name)
}

// WithRemark puts another name on a built link, in its #fragment (withUriRemark).
// vmess links carry the name inside their payload: they come with vmess.
func WithRemark(uri, remark string) string {
	if uri == "" {
		return uri
	}
	base, _, _ := strings.Cut(uri, "#")
	return base + "#" + EncodeURIComponent(remark)
}

// PlainList is encodePlainList: the non-empty links one per line, in base64.
func PlainList(uris []string) string {
	kept := make([]string, 0, len(uris))
	for _, u := range uris {
		if u != "" {
			kept = append(kept, u)
		}
	}
	return base64.StdEncoding.EncodeToString([]byte(strings.Join(kept, "\n")))
}
