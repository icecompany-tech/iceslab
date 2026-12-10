package contract

import (
	"maps"
	"slices"
	"strings"
)

// The format rules of packages/shared/src/transport.ts and transport-support.ts:
// which subscription format carries which door, and which xray transport. Rules, not
// data: nothing here reads a table. Tables are built per call, the codex keeps no
// package state.

// FormatNames are the formats a subscription is served in, in their order
// (transport.ts:151-175).
func FormatNames() []string {
	return []string{
		"plain", "raw", "json", "clash", "mihomo", "stash", "clash-legacy", "singbox", "wgconf", "amneziavpn",
		"xrayjson", "xrayjson-array", "xkeen", "outline", "surge", "quantumultx", "loon",
	}
}

// ProtocolNames are the public subscription protocol names in panel order.
func ProtocolNames() []string {
	return []string{"hysteria", "xray", "amneziawg", "naive", "shadowsocks", "mtproto", "mieru", "tuic", "anytls", "shadowtls"}
}

// Doors are what a client dials: an xray subprotocol or a protocol (transport.ts:190-205).
func Doors() []string {
	return []string{
		"vless", "vmess", "trojan", "socks", "http", "hysteria", "shadowsocks", "tuic", "anytls", "shadowtls",
		"mieru", "naive", "mtproto", "amneziawg",
	}
}

// XrayTransportDoors are the doors the transport table covers.
func XrayTransportDoors() []string { return []string{"vless", "vmess", "trojan"} }

// The words a format answers about a door with.
const (
	WhyNative         = "native"
	WhyLacksProtocol  = "client-lacks-protocol"
	WhyLacksCipher    = "client-lacks-cipher"
	WhyNoURIStandard  = "no-uri-standard"
	WhyNotYet         = "not-yet"
	WhyLacksTransport = "client-lacks-transport"
)

// The security layers of an xray endpoint; default is REALITY.
const (
	LayerDefault = "default"
	LayerTLS     = "tls"
	LayerNone    = "none"
)

const (
	xrayProtocol    = "xray"
	defaultXrayDoor = "vless"
	ss2022Prefix    = "2022-"
)

// A cell of the door table: carried, carried but not over REALITY, carried but not
// with a 2022 cipher, or a gap word (Why*).
const (
	cellYes       = "yes"
	cellNoReality = "yes-no-reality"
	cellNoSs2022  = "yes-no-ss2022"
)

// doorTable is formatTable: every door not named is one the clients cannot speak.
func doorTable(cells ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, d := range Doors() {
		out[d] = WhyLacksProtocol
	}
	for _, c := range cells {
		maps.Copy(out, c)
	}
	return out
}

// formatDoors is FORMAT_DOORS (transport.ts:303-405).
func formatDoors() map[string]map[string]string {
	xray := map[string]string{"vless": cellYes, "vmess": cellYes, "trojan": cellYes, "socks": cellYes, "http": cellYes}
	mihomo := doorTable(xray, map[string]string{
		"hysteria": cellYes, "shadowsocks": cellYes, "tuic": cellYes, "anytls": cellYes, "shadowtls": cellYes,
		"mieru": cellYes, "amneziawg": WhyNotYet,
	})
	links := doorTable(xray, map[string]string{
		"hysteria": cellYes, "shadowsocks": cellYes, "tuic": cellYes, "anytls": cellYes, "mieru": cellYes,
		"naive": cellYes, "mtproto": cellYes, "shadowtls": WhyNoURIStandard, "amneziawg": WhyNoURIStandard,
	})
	all := map[string]string{}
	for _, d := range Doors() {
		all[d] = cellYes
	}
	return map[string]map[string]string{
		"plain":  links,
		"raw":    links,
		"json":   all,
		"clash":  mihomo,
		"mihomo": mihomo,
		"stash": doorTable(xray, map[string]string{
			"hysteria": cellYes, "shadowsocks": cellYes, "tuic": cellYes, "anytls": cellYes, "shadowtls": cellYes, "mieru": cellYes,
		}),
		"clash-legacy": doorTable(map[string]string{
			"vmess": cellNoReality, "trojan": cellNoReality, "socks": cellYes, "http": cellYes, "shadowsocks": cellNoSs2022,
		}),
		"singbox": doorTable(xray, map[string]string{
			"hysteria": cellYes, "shadowsocks": cellYes, "tuic": cellYes, "anytls": cellYes, "shadowtls": cellYes, "naive": WhyNotYet,
		}),
		"wgconf":         doorTable(map[string]string{"amneziawg": cellYes}),
		"amneziavpn":     doorTable(map[string]string{"amneziawg": cellYes}),
		"xrayjson":       doorTable(xray, map[string]string{"hysteria": WhyNotYet, "shadowsocks": WhyNotYet}),
		"xrayjson-array": doorTable(xray, map[string]string{"hysteria": cellYes, "shadowsocks": WhyNotYet}),
		"xkeen":          doorTable(xray, map[string]string{"hysteria": WhyNotYet, "shadowsocks": WhyNotYet}),
		"outline":        doorTable(map[string]string{"shadowsocks": cellNoSs2022}),
		"surge": doorTable(map[string]string{
			"vmess": cellNoReality, "trojan": cellNoReality, "hysteria": cellYes, "shadowsocks": cellYes,
			"socks": WhyNotYet, "http": WhyNotYet, "tuic": WhyNotYet, "shadowtls": WhyNotYet, "anytls": WhyNotYet,
		}),
		"quantumultx": doorTable(map[string]string{
			"vless": cellYes, "vmess": cellYes, "trojan": cellYes, "shadowsocks": cellYes,
			"socks": WhyNotYet, "http": WhyNotYet, "anytls": WhyNotYet,
		}),
		"loon": doorTable(map[string]string{
			"vless": cellYes, "vmess": cellYes, "trojan": cellYes, "hysteria": cellYes, "shadowsocks": cellYes,
			"socks": WhyNotYet, "http": WhyNotYet, "anytls": WhyNotYet, "shadowtls": WhyNotYet,
		}),
	}
}

// DoorOf is the door of a profile: its xray subprotocol, vless when it names none, or
// its protocol (transport.ts:210-213).
func DoorOf(protocol string, subprotocol *string) string {
	if protocol != xrayProtocol {
		return protocol
	}
	if subprotocol == nil {
		return defaultXrayDoor
	}
	return *subprotocol
}

// FormatCarries is what a format answers about one door over one security layer;
// an unknown cipher is carried, a gate refuses only on a fact (transport.ts:411-426).
func FormatCarries(format, door, securityLayer string, ssMethod *string) (bool, string) {
	switch cell := formatDoors()[format][door]; cell {
	case cellYes:
	case cellNoReality:
		if securityLayer == "" || securityLayer == LayerDefault {
			return false, WhyLacksProtocol
		}
	case cellNoSs2022:
		if ssMethod != nil && strings.HasPrefix(*ssMethod, ss2022Prefix) {
			return false, WhyLacksCipher
		}
	default:
		return false, cell
	}
	return true, WhyNative
}

// ClientSecurityLayer is the layer a client sees on an xray endpoint: a host's tls or
// none wins, then the profile's own, REALITY by default; vmess has no REALITY
// (transport-support.ts:227-240).
func ClientSecurityLayer(subprotocol, security *string, hostOverride string) string {
	layer := LayerDefault
	switch {
	case hostOverride == LayerTLS || hostOverride == LayerNone:
		layer = hostOverride
	case security != nil && *security == LayerNone:
		layer = LayerNone
	case security != nil && *security == LayerTLS:
		layer = LayerTLS
	}
	if subprotocol != nil && *subprotocol == "vmess" && layer == LayerDefault {
		return LayerNone
	}
	return layer
}

// The cells of the transport table.
const (
	served     = "served"
	skipped    = "skipped"
	notReality = "not-reality"
	tlsOnly    = "tls-only"
)

type row map[string]string

func rowOf(base row, cells row) row {
	out := maps.Clone(base)
	maps.Copy(out, cells)
	return out
}

// transportSupport is TRANSPORT_SUPPORT (transport-support.ts:88-115).
func transportSupport() map[string]map[string]row {
	all := row{"raw": served, "ws": served, "httpupgrade": served, "grpc": served, "xhttp": served, "xhttp-mode": served, "kcp": served}
	rawWS := row{"raw": served, "ws": served, "httpupgrade": skipped, "grpc": skipped, "xhttp": skipped, "xhttp-mode": skipped, "kcp": skipped}
	none := row{"raw": skipped, "ws": skipped, "httpupgrade": skipped, "grpc": skipped, "xhttp": skipped, "xhttp-mode": skipped, "kcp": skipped}
	singbox := row{"raw": served, "ws": served, "httpupgrade": served, "grpc": served, "xhttp": skipped, "xhttp-mode": skipped, "kcp": skipped}
	surge := rowOf(none, row{"raw": notReality, "ws": notReality})
	return map[string]map[string]row{
		"clash":    {"vless": rowOf(all, row{"kcp": skipped}), "vmess": singbox, "trojan": singbox},
		"singbox":  {"vless": singbox, "vmess": singbox, "trojan": singbox},
		"xrayjson": {"vless": all, "vmess": all, "trojan": all},
		"quantumultx": {
			"vless":  rowOf(none, row{"raw": served, "ws": notReality}),
			"vmess":  rowOf(none, row{"raw": served, "ws": notReality}),
			"trojan": rowOf(none, row{"raw": served, "ws": tlsOnly}),
		},
		"loon":        {"vless": rawWS, "vmess": rawWS, "trojan": rawWS},
		"surge":       {"vless": none, "vmess": surge, "trojan": surge},
		"vless-link":  {"vless": all, "vmess": none, "trojan": none},
		"vmess-link":  {"vless": none, "vmess": all, "trojan": none},
		"trojan-link": {"vless": none, "vmess": none, "trojan": all},
		"stash": {
			"vless":  rowOf(none, row{"raw": served, "ws": served, "grpc": served, "xhttp": served, "xhttp-mode": served}),
			"vmess":  rowOf(none, row{"raw": served, "ws": served, "grpc": served}),
			"trojan": rowOf(none, row{"raw": served, "ws": served, "grpc": served}),
		},
		"clash-legacy": {
			"vless":  none,
			"vmess":  rowOf(none, row{"raw": served, "ws": served, "grpc": served}),
			"trojan": rowOf(none, row{"raw": tlsOnly, "ws": tlsOnly, "grpc": tlsOnly}),
		},
	}
}

// transportColumn is the column of a network: none or tcp is raw, xhttp with a mode
// that is not auto its own; "" for a network the table does not know
// (transport-support.ts:249-253).
func transportColumn(network, xhttpMode string) string {
	n := network
	if n == "" || n == "tcp" {
		n = "raw"
	}
	if n == "xhttp" {
		if xhttpMode != "" && xhttpMode != "auto" {
			return "xhttp-mode"
		}
		return "xhttp"
	}
	if slices.Contains([]string{"raw", "ws", "httpupgrade", "grpc", "xhttp-mode", "kcp"}, n) {
		return n
	}
	return ""
}

// TransportServed says whether a transport format carries an xray endpoint; what the
// table does not know is not carried (transport-support.ts:263-284).
func TransportServed(format, subprotocol, network, xhttpMode, securityLayer string) bool {
	if subprotocol == "" {
		subprotocol = defaultXrayDoor
	}
	r, ok := transportSupport()[format][subprotocol]
	if !ok {
		return false
	}
	column := transportColumn(network, xhttpMode)
	if column == "" {
		return false
	}
	if securityLayer == "" {
		securityLayer = LayerDefault
	}
	switch r[column] {
	case served:
		return true
	case notReality:
		return securityLayer != LayerDefault
	case tlsOnly:
		return securityLayer == LayerTLS
	}
	return false
}
