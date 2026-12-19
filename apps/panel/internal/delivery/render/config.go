package render

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
)

// ConfigEndpoint is assembled after authorization and cascade expansion. Its
// display name and connection identity match the endpoint seen by Fastify.
type ConfigEndpoint struct {
	XHTTPMode                                                 *string // distinguishes a missing mode from an explicit empty string
	XrayUpMbps, XrayDownMbps                                  string  // JS number spelling, including zero, only for HY2 in Xray JSON Array
	PathSet, HostHeaderSet                                    bool    // preserve explicit empty WebSocket overrides
	SurgePortRange                                            string  // JS-truthy hopping pair, including legacy non-numeric values
	Link                                                      RealityLink
	Key, NodeID, Protocol, Subprotocol                        string
	RouteLabel                                                *string
	Username, Password, Method, ServerName, CongestionControl string
	Hysteria                                                  *HysteriaOptions
	CertPEM, CertServerName, Handshake, SSMethod, SSPassword  string
	PortStart, PortEnd, ServerDescription                     string
	UpMbps, DownMbps, ObfsPassword                            json.RawMessage
}

type ConfigOptions struct {
	TLSFragment           bool
	CustomRules           []json.RawMessage
	Frame                 *ConfigFrame
	RoutingPreset, Bundle string
	OwnPresetRules        []DeviceRouteRule
	Domains               ConfigDomains
}

type ConfigDomains struct {
	Direct []string `json:"direct,omitempty"`
	Proxy  []string `json:"proxy,omitempty"`
	Block  []string `json:"block,omitempty"`
}

type DeviceRouteRule struct {
	Match  []string `json:"match"`
	Action string   `json:"action"`
	Note   string   `json:"note,omitempty"`
}

func (o ConfigOptions) EffectiveRules() []DeviceRouteRule {
	if o.OwnPresetRules != nil {
		return o.OwnPresetRules
	}
	var sites []string
	var ip string
	switch o.RoutingPreset {
	case "ru-split":
		sites, ip = []string{"geosite:category-ru", "geosite:category-gov-ru"}, "geoip:ru"
	case "cn-split":
		sites, ip = []string{"geosite:cn"}, "geoip:cn"
	default:
		return nil
	}
	return []DeviceRouteRule{
		{Match: []string{"geosite:category-ads-all"}, Action: "block"},
		{Match: sites, Action: "direct"},
		{Match: []string{"geoip:private", ip}, Action: "direct"},
	}
}

func configEndpointID(e ConfigEndpoint) string {
	key := e.Key
	if key == "" {
		transport := ""
		if e.Protocol == "xray" {
			if e.Subprotocol == "socks" || e.Subprotocol == "http" {
				transport = e.Subprotocol
			} else if e.Link.Network != nil {
				transport = *e.Link.Network
			}
		}
		key = strings.Join([]string{e.NodeID, e.Link.Name, e.Link.Host, strconv.Itoa(e.Link.Port), e.Protocol, transport}, "|")
	}
	hash := sha256.Sum256([]byte(key))
	return hex.EncodeToString(hash[:4])
}

func newConfigTagger() func(ConfigEndpoint, string) string {
	used := make(map[string]bool)
	return func(e ConfigEndpoint, base string) string {
		tag := base
		if used[tag] {
			prefix := base + "-" + configEndpointID(e)[:4]
			tag = prefix
			for n := 2; used[tag]; n++ {
				tag = prefix + "-" + strconv.Itoa(n)
			}
		}
		used[tag] = true
		return tag
	}
}

// TransportServed mirrors the transport table used by the full-config builders.
func (e ConfigEndpoint) TransportServed(format string) bool {
	if e.Protocol != "xray" {
		return true
	}
	if e.Subprotocol == "socks" || e.Subprotocol == "http" {
		switch format {
		case "outline", "surge", "quantumultx", "loon":
			return false
		default:
			return true
		}
	}
	vless := e.Subprotocol == "" || e.Subprotocol == "vless"
	if !vless && e.Subprotocol != "vmess" && e.Subprotocol != "trojan" {
		return false
	}
	network := e.Link.NetworkName()
	raw := network == "" || network == "raw" || network == "tcp"
	reality := e.Link.SecurityLayer == "" || e.Link.SecurityLayer == "default"
	switch format {
	case "outline":
		return false
	case "loon":
		return raw || network == "ws"
	case "surge":
		return !vless && !reality && (raw || network == "ws")
	case "quantumultx":
		return raw || network == "ws" && !reality && (e.Subprotocol != "trojan" || e.Link.SecurityLayer == "tls")
	}
	xray := format == "xrayjson" || format == "xrayjson-array"
	switch network {
	case "", "raw", "tcp", "ws", "grpc":
		if format == "clash-legacy" {
			return e.Subprotocol == "vmess" || e.Subprotocol == "trojan" && e.Link.SecurityLayer == "tls"
		}
		return true
	case "httpupgrade":
		return format != "stash" && format != "clash-legacy"
	case "xhttp", "xhttp-mode":
		return xray || vless && (format == "mihomo" || format == "clash" || format == "stash")
	case "kcp":
		return xray
	default:
		return false
	}
}
