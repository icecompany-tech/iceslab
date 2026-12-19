package app

import (
	"net"
	"strconv"
	"strings"
)

// ProfileConnectDestTarget is the synthetic REALITY destination target. It is
// a target description only; no socket is opened and no probe verdict is
// implied by this value.
type ProfileConnectDestTarget struct {
	BindingID  string
	HostID     *string
	HostRemark string
	Protocol   string
	NodeName   string
	Endpoint   string
	Port       int32
	Probe      string
	Kind       string
	SNI        string
}

// ProjectProfileConnectDest mirrors the Fastify test-connect destination row.
// It returns false when the profile is not xray or has no usable realityDest.
// Userinfo, URL schemes and malformed bracketed hosts are refused rather than
// copied into a later network call.
func ProjectProfileConnectDest(profile ProfileConnectProjection) (ProfileConnectDestTarget, bool) {
	if profile.Protocol != "xray" || profile.RealityDest == "" {
		return ProfileConnectDestTarget{}, false
	}
	host, port, ok := parseRealityDest(profile.RealityDest)
	if !ok {
		return ProfileConnectDestTarget{}, false
	}
	sni := host
	if len(profile.RealityServerNames) > 0 && profile.RealityServerNames[0] != "" {
		sni = profile.RealityServerNames[0]
	}
	return ProfileConnectDestTarget{
		BindingID: "reality-dest", HostRemark: "REALITY dest", Protocol: "xray",
		NodeName: "-", Endpoint: host, Port: port, Probe: "tls", Kind: "dest", SNI: sni,
	}, true
}

func parseRealityDest(raw string) (string, int32, bool) {
	if raw == "" || raw != strings.TrimSpace(raw) || strings.ContainsAny(raw, "/\\@") || strings.Contains(raw, "://") {
		return "", 0, false
	}
	if strings.HasPrefix(raw, "[") {
		close := strings.IndexByte(raw, ']')
		if close < 2 {
			return "", 0, false
		}
		inner := raw[1:close]
		ip := net.ParseIP(inner)
		if !strings.Contains(inner, ":") || ip == nil || ip.To4() != nil {
			return "", 0, false
		}
		host := raw[:close+1]
		rest := raw[close+1:]
		if rest == "" {
			return host, 443, true
		}
		if !strings.HasPrefix(rest, ":") {
			return "", 0, false
		}
		return host, parseDestPort(rest[1:]), true
	}
	if strings.Count(raw, ":") > 1 {
		if net.ParseIP(raw) == nil {
			return "", 0, false
		}
		return raw, 443, true
	}
	host := raw
	port := int32(443)
	if colon := strings.LastIndexByte(raw, ':'); colon >= 0 {
		host = raw[:colon]
		port = parseDestPort(raw[colon+1:])
	}
	if host == "" || net.ParseIP(host) == nil && !validDestHostname(host) {
		return "", 0, false
	}
	return host, port, true
}

func parseDestPort(raw string) int32 {
	port, err := strconv.Atoi(raw)
	if err != nil || port <= 0 || port > 65535 {
		return 443
	}
	return int32(port)
}

func validDestHostname(host string) bool {
	if len(host) == 0 || len(host) > 253 || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, r := range label {
			if r != '-' && r != '_' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
				return false
			}
		}
	}
	return true
}
