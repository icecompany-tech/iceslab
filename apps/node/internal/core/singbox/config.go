package singbox

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
)

// sing-box config structs, only the subset we render for a TUIC inbound.
// Full schema: https://sing-box.sagernet.org/configuration/

type sbConfig struct {
	Log          sbLog           `json:"log"`
	Inbounds     []sbInbound     `json:"inbounds"`
	Outbounds    []sbOutbound    `json:"outbounds"`
	Services     []sbService     `json:"services,omitempty"`
	Experimental *sbExperimental `json:"experimental,omitempty"`
}

// sbService is the ssm-api service (sing-box 1.12+): a REST API on loopback
// that manages the users of a managed shadowsocks inbound at runtime.
type sbService struct {
	Type       string            `json:"type"`
	Listen     string            `json:"listen"`
	ListenPort int               `json:"listen_port"`
	Servers    map[string]string `json:"servers"`
}

type sbLog struct {
	Level     string `json:"level"`
	Timestamp bool   `json:"timestamp"`
}

type sbInbound struct {
	Type              string   `json:"type"`
	Tag               string   `json:"tag"`
	Listen            string   `json:"listen"`
	ListenPort        int      `json:"listen_port"`
	Users             []sbUser `json:"users"`
	CongestionControl string   `json:"congestion_control,omitempty"`
	// TLS is a pointer so protocols without TLS (shadowsocks) omit the block
	// entirely - sing-box strict-decodes and rejects a "tls" key on an ss inbound.
	TLS *sbTLS `json:"tls,omitempty"`

	// shadowsocks-only: cipher + server-level iPSK (omitted for others).
	Method   string `json:"method,omitempty"`
	Password string `json:"password,omitempty"`
	// Managed: the inbound's users come from the ssm-api service, not from
	// this file. shadowsocks only.
	Managed bool `json:"managed,omitempty"`

	// hysteria2-only knobs (omitted for every other protocol).
	UpMbps                int     `json:"up_mbps,omitempty"`
	DownMbps              int     `json:"down_mbps,omitempty"`
	IgnoreClientBandwidth bool    `json:"ignore_client_bandwidth,omitempty"`
	Obfs                  *sbObfs `json:"obfs,omitempty"`
	Masquerade            string  `json:"masquerade,omitempty"`
}

// sbObfs is the hysteria2 salamander QUIC obfuscation block.
type sbObfs struct {
	Type     string `json:"type"`
	Password string `json:"password"`
}

type sbUser struct {
	Name     string `json:"name"`
	UUID     string `json:"uuid,omitempty"`
	Password string `json:"password,omitempty"`
	// Flow carries VLESS Vision ("xtls-rprx-vision") when the xray-family engine
	// renders a vless inbound; empty/omitted for every other protocol.
	Flow string `json:"flow,omitempty"`
	// AlterID is emitted only for VMess users (pointer so an explicit 0 -
	// "disable legacy MD5 auth" - serializes, while nil omits the key for
	// tuic/anytls/vless/trojan).
	AlterID *int `json:"alterId,omitempty"`
}

type sbTLS struct {
	Certificate     []string   `json:"certificate,omitempty"`
	Key             []string   `json:"key,omitempty"`
	Enabled         bool       `json:"enabled"`
	ServerName      string     `json:"server_name,omitempty"`
	ALPN            []string   `json:"alpn,omitempty"`
	CertificatePath string     `json:"certificate_path,omitempty"`
	KeyPath         string     `json:"key_path,omitempty"`
	Reality         *sbReality `json:"reality,omitempty"`
}

// sbReality is the inbound REALITY block (sing-box tls.reality). private_key is
// the same x25519 key xray uses; short_id is an array of hex strings; handshake
// is the camouflage target unverified probes are forwarded to.
type sbReality struct {
	Enabled           bool        `json:"enabled"`
	Handshake         sbHandshake `json:"handshake"`
	PrivateKey        string      `json:"private_key"`
	ShortID           []string    `json:"short_id"`
	MaxTimeDifference string      `json:"max_time_difference,omitempty"`
}

type sbHandshake struct {
	Server     string `json:"server"`
	ServerPort int    `json:"server_port"`
}

type sbOutbound struct {
	Type string `json:"type"`
	Tag  string `json:"tag"`
}

// experimental.v2ray_api drives per-user traffic stats. sing-box implements the
// V2Ray StatsService gRPC; we read it with the xray binary as a generic client
// (sing-box ships no stats CLI; the node-agent is zero-dependency by design).
type sbExperimental struct {
	V2RayAPI *sbV2RayAPI `json:"v2ray_api,omitempty"`
}

type sbV2RayAPI struct {
	Listen string  `json:"listen"`
	Stats  sbStats `json:"stats"`
}

type sbStats struct {
	Enabled bool     `json:"enabled"`
	Users   []string `json:"users,omitempty"`
}

// InboundConfig is the panel-pushed TUIC inbound shape (subset of the
// ApplyInbound config blob). All fields are comparable so the adapter can
// diff old vs new with `==` and skip a restart on no-op pushes.
type InboundConfig struct {
	TLSCertPEM        string
	TLSKeyPEM         string
	ListenPort        int
	ServerName        string
	CongestionControl string

	// ───── xray-family fields (engine=singbox for vless/vmess/trojan) ─────
	// All zero for tuic/anytls. Kept as scalars (short IDs as a CSV string) so
	// InboundConfig stays comparable for the ApplyInbound `==` no-op diff.
	Subprotocol        string // "vless" (default) | "vmess" | "trojan"
	RealityDest        string // "host:port" camouflage target
	RealityServerName  string // single SNI -> sing-box tls.server_name
	RealityPrivateKey  string // x25519 private key (same format xray uses)
	RealityShortIDsCSV string // comma-joined hex short IDs
	RealityMaxTimeDiff int    // ms; 0 omits the field
	Flow               string // "xtls-rprx-vision" for vless Vision; vless-only

	// ───── hy2-family fields (engine=singbox for hysteria2) ─────
	// Zero for every other protocol. ServerName (above) doubles as the hy2 TLS
	// SNI when the panel sends one.
	ObfsPassword   string // salamander obfs password; empty disables obfs
	MasqueradeURL  string // http(s) reverse-proxy masquerade; empty disables
	BrutalUpMbps   int    // Brutal CC server up cap; 0 omits
	BrutalDownMbps int    // Brutal CC server down cap; 0 omits

	// ───── ss-family fields (engine=singbox for shadowsocks) ─────
	// Zero for every other protocol.
	Method    string // SS2022 cipher (2022-blake3-*)
	ServerPSK string // SS2022 server-level iPSK

	// ───── shadowtls-family fields (protocol shadowtls) ─────
	// The inner shadowsocks reuses Method + ServerPSK above as a single
	// server-wide key (no per-user uPSK - per-user auth is the shadowtls layer).
	ShadowtlsHandshake string // camouflage "host[:port]" the shadowtls inbound fronts
}

// userEntry is the per-user TUIC credential the adapter tracks in memory,
// keyed by userId.
type userEntry struct {
	UUID     string
	Password string
	Username string
	// Inbounds: the inbound ids this user is on, sorted and comma-joined so
	// the struct stays comparable; empty is every inbound (A-022).
	Inbounds string
}

// servesOn: the user belongs on the inbound with this id.
func (u userEntry) servesOn(id string) bool {
	if u.Inbounds == "" {
		return true
	}
	for _, s := range strings.Split(u.Inbounds, ",") {
		if s == id {
			return true
		}
	}
	return false
}

// renderConfig builds the full sing-box config JSON for a single TUIC inbound.
// Users are sorted by userId so the output is deterministic. When statsListen
// is non-empty, an experimental.v2ray_api block is emitted so sing-box counts
// per-user traffic (read later via the xray-binary stats client).
//
// TLS is mandatory for TUIC; we always emit the cert/key paths, ALPN h3, and
// the panel-supplied server_name.
func renderConfig(certPath, keyPath, statsListen string, inbound InboundConfig, users map[string]userEntry) ([]byte, error) {
	cc := inbound.CongestionControl
	if cc == "" {
		cc = "bbr"
	}

	ids := make([]string, 0, len(users))
	for id := range users {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	sbUsers := make([]sbUser, 0, len(ids))
	for _, id := range ids {
		e := users[id]
		// Name = userId so the v2ray stats key (user>>><name>>>traffic>>>...)
		// maps straight back to the panel's userId.
		sbUsers = append(sbUsers, sbUser{Name: id, UUID: e.UUID, Password: e.Password})
	}

	cfg := sbConfig{
		Log: sbLog{Level: "warn", Timestamp: true},
		Inbounds: []sbInbound{{
			Type:              "tuic",
			Tag:               "tuic-in",
			Listen:            "0.0.0.0",
			ListenPort:        inbound.ListenPort,
			Users:             sbUsers,
			CongestionControl: cc,
			TLS: &sbTLS{
				Enabled:         true,
				ServerName:      inbound.ServerName,
				ALPN:            []string{"h3"},
				CertificatePath: certPath,
				KeyPath:         keyPath,
			},
		}},
		Outbounds: []sbOutbound{{Type: "direct", Tag: "direct"}},
	}

	if statsListen != "" {
		cfg.Experimental = &sbExperimental{
			V2RayAPI: &sbV2RayAPI{
				Listen: statsListen,
				Stats:  sbStats{Enabled: true, Users: ids},
			},
		}
	}

	return json.MarshalIndent(cfg, "", "  ")
}

// renderAnytlsConfig builds the sing-box config for a single AnyTLS inbound.
// AnyTLS is TCP+TLS with password-only auth (no uuid, no congestion control);
// padding_scheme is left at the sing-box default. TLS is required, so cert/key
// are always emitted. Stats wiring is identical to TUIC.
func renderAnytlsConfig(certPath, keyPath, statsListen string, inbound InboundConfig, users map[string]userEntry) ([]byte, error) {
	ids := make([]string, 0, len(users))
	for id := range users {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	sbUsers := make([]sbUser, 0, len(ids))
	for _, id := range ids {
		e := users[id]
		// Name = userId for stable v2ray stats keys. AnyTLS is password-only,
		// so UUID stays empty (omitted by `omitempty`).
		sbUsers = append(sbUsers, sbUser{Name: id, Password: e.Password})
	}

	cfg := sbConfig{
		Log: sbLog{Level: "warn", Timestamp: true},
		Inbounds: []sbInbound{{
			Type:       "anytls",
			Tag:        "anytls-in",
			Listen:     "0.0.0.0",
			ListenPort: inbound.ListenPort,
			Users:      sbUsers,
			TLS: &sbTLS{
				Enabled:         true,
				ServerName:      inbound.ServerName,
				CertificatePath: certPath,
				KeyPath:         keyPath,
			},
		}},
		Outbounds: []sbOutbound{{Type: "direct", Tag: "direct"}},
	}

	if statsListen != "" {
		cfg.Experimental = &sbExperimental{
			V2RayAPI: &sbV2RayAPI{
				Listen: statsListen,
				Stats:  sbStats{Enabled: true, Users: ids},
			},
		}
	}

	return json.MarshalIndent(cfg, "", "  ")
}

// renderXrayFamilyConfig builds the sing-box config for a vless/vmess/trojan
// inbound served by the sing-box engine (engine-choice). Security is REALITY
// (steal-others): the same x25519 key + short IDs + camouflage dest xray uses,
// so a vless:// / vmess:// / trojan:// link works against either engine. Stats
// wiring (v2ray_api) is identical to the other sing-box protocols.
//
// Per-protocol user shape:
//   - vless: uuid + flow (Vision)
//   - vmess: uuid + alterId 0
//   - trojan: password (== the user's xray uuid, mirroring the xray adapter's
//     reuse of user.xrayUuid as the trojan password)
func renderXrayFamilyConfig(statsListen string, inbound InboundConfig, users map[string]userEntry) ([]byte, error) {
	sub := inbound.Subprotocol
	if sub == "" {
		sub = "vless"
	}

	host, port := splitHostPort(inbound.RealityDest, 443)
	tls := sbTLS{
		Enabled:    true,
		ServerName: inbound.RealityServerName,
		Reality: &sbReality{
			Enabled:    true,
			Handshake:  sbHandshake{Server: host, ServerPort: port},
			PrivateKey: inbound.RealityPrivateKey,
			ShortID:    splitCSV(inbound.RealityShortIDsCSV),
		},
	}
	if inbound.RealityMaxTimeDiff > 0 {
		tls.Reality.MaxTimeDifference = fmt.Sprintf("%dms", inbound.RealityMaxTimeDiff)
	}

	ids := sortedIDs(users)
	zero := 0
	sbUsers := make([]sbUser, 0, len(ids))
	for _, id := range ids {
		e := users[id]
		u := sbUser{Name: id} // Name = userId -> stable v2ray stats key.
		switch sub {
		case "trojan":
			u.Password = e.Password
		case "vmess":
			u.UUID = e.UUID
			u.AlterID = &zero
		default: // vless
			u.UUID = e.UUID
			u.Flow = inbound.Flow // empty when Vision is off
		}
		sbUsers = append(sbUsers, u)
	}

	cfg := sbConfig{
		Log: sbLog{Level: "warn", Timestamp: true},
		Inbounds: []sbInbound{{
			Type:       sub,
			Tag:        sub + "-in",
			Listen:     "0.0.0.0",
			ListenPort: inbound.ListenPort,
			Users:      sbUsers,
			TLS:        &tls,
		}},
		Outbounds: []sbOutbound{{Type: "direct", Tag: "direct"}},
	}

	if statsListen != "" {
		cfg.Experimental = &sbExperimental{
			V2RayAPI: &sbV2RayAPI{
				Listen: statsListen,
				Stats:  sbStats{Enabled: true, Users: ids},
			},
		}
	}

	return json.MarshalIndent(cfg, "", "  ")
}

// sortedIDs returns the user IDs sorted, for deterministic config output.
func sortedIDs(users map[string]userEntry) []string {
	ids := make([]string, 0, len(users))
	for id := range users {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// splitCSV splits a comma-joined list, trimming blanks. Returns a non-nil empty
// slice for "" so the rendered JSON carries `[]`, never `null`.
func splitCSV(s string) []string {
	out := []string{}
	if s == "" {
		return out
	}
	for _, p := range strings.Split(s, ",") {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// splitHostPort parses "host:port"; a missing/invalid port falls back to defPort.
func splitHostPort(hostPort string, defPort int) (string, int) {
	if hostPort == "" {
		return "", defPort
	}
	host, portStr, err := net.SplitHostPort(hostPort)
	if err != nil {
		return hostPort, defPort // no port present: whole value is the host
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port == 0 {
		return host, defPort
	}
	return host, port
}

// renderHysteria2Config builds the sing-box config for a hysteria2 inbound
// served by the sing-box engine (engine-choice). TLS is mandatory - it reuses
// the self-signed cert/key from bootstrap-singbox.sh (like tuic/anytls), so the
// client connects with cert verification off. Per-user auth is the inline
// users[] password (= the user's HysteriaPassword), unlike the xray-hysteria
// path which authenticates via an HTTP callback.
//
// Brutal or BBR by the native path's rule (A-154, 22.10): a profile with a
// bandwidth gets up_mbps/down_mbps and Brutal, one without gets
// ignore_client_bandwidth and BBR. Both were written together, which sing-box
// documents as a conflict and which forced Brutal on the client, the opposite
// of what the same profile did on native hysteria (Brutal off on both sides).
// Measured 22.10 on 1.13.14 with a hysteria client declaring 30/40 Mbps: up/down
// alone, client tx 3750000 (Brutal); the flag alone, client tx 0 (BBR).
func renderHysteria2Config(certPath, keyPath, statsListen string, inbound InboundConfig, users map[string]userEntry) ([]byte, error) {
	ids := sortedIDs(users)
	sbUsers := make([]sbUser, 0, len(ids))
	for _, id := range ids {
		sbUsers = append(sbUsers, sbUser{Name: id, Password: users[id].Password})
	}

	in := sbInbound{
		Type:                  "hysteria2",
		Tag:                   "hy2-in",
		Listen:                "0.0.0.0",
		ListenPort:            inbound.ListenPort,
		Users:                 sbUsers,
		IgnoreClientBandwidth: inbound.BrutalUpMbps == 0 && inbound.BrutalDownMbps == 0,
		TLS: &sbTLS{
			Enabled:         true,
			ServerName:      inbound.ServerName,
			CertificatePath: certPath,
			KeyPath:         keyPath,
		},
	}
	if inbound.TLSCertPEM != "" || inbound.TLSKeyPEM != "" {
		if _, err := tls.X509KeyPair([]byte(inbound.TLSCertPEM), []byte(inbound.TLSKeyPEM)); err != nil {
			return nil, fmt.Errorf("invalid Hysteria TLS pair")
		}
		in.TLS.CertificatePath, in.TLS.KeyPath = "", ""
		in.TLS.Certificate = strings.Split(strings.TrimSpace(inbound.TLSCertPEM), "\n")
		in.TLS.Key = strings.Split(strings.TrimSpace(inbound.TLSKeyPEM), "\n")
	}
	if inbound.BrutalUpMbps > 0 {
		in.UpMbps = inbound.BrutalUpMbps
	}
	if inbound.BrutalDownMbps > 0 {
		in.DownMbps = inbound.BrutalDownMbps
	}
	if inbound.ObfsPassword != "" {
		in.Obfs = &sbObfs{Type: "salamander", Password: inbound.ObfsPassword}
	}
	if inbound.MasqueradeURL != "" {
		in.Masquerade = inbound.MasqueradeURL
	}

	cfg := sbConfig{
		Log:       sbLog{Level: "warn", Timestamp: true},
		Inbounds:  []sbInbound{in},
		Outbounds: []sbOutbound{{Type: "direct", Tag: "direct"}},
	}

	if statsListen != "" {
		cfg.Experimental = &sbExperimental{
			V2RayAPI: &sbV2RayAPI{
				Listen: statsListen,
				Stats:  sbStats{Enabled: true, Users: ids},
			},
		}
	}

	return json.MarshalIndent(cfg, "", "  ")
}

// renderShadowtlsConfig builds the sing-box config for a ShadowTLS v3 inbound.
// ShadowTLS is a TLS-camouflage wrapper, not a transport itself: the shadowtls
// inbound fronts a real TLS handshake to `handshake` (a whitelisted site) and
// `detour`s decrypted traffic to an inner single-key shadowsocks inbound bound
// to loopback. Per-user auth is the shadowtls users[] password; the inner ss
// uses one server-wide key (panel-generated, valid base64), so this sidesteps
// the per-user SS2022 key-format problem that blocks ss-via-singbox. Built with
// maps because the two inbounds are heterogeneous (the inner ss carries no
// users[]/tls/listen_port, which the shared sbInbound struct can't express).
func renderShadowtlsConfig(statsListen string, inbound InboundConfig, users map[string]userEntry) ([]byte, error) {
	ids := sortedIDs(users)
	stUsers := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		stUsers = append(stUsers, map[string]any{"name": id, "password": users[id].Password})
	}

	host, port := splitHostPort(inbound.ShadowtlsHandshake, 443)

	inbounds := []any{
		map[string]any{
			"type":        "shadowtls",
			"tag":         "shadowtls-in",
			"listen":      "0.0.0.0",
			"listen_port": inbound.ListenPort,
			"version":     3,
			"users":       stUsers,
			"handshake":   map[string]any{"server": host, "server_port": port},
			"strict_mode": true,
			"detour":      "shadowtls-ss-in",
		},
		// Inner shadowsocks: single server-wide key, loopback, no listen_port
		// (reached only via the detour). 2022-blake3 ciphers need a base64 key of
		// the cipher's length - the panel generates a valid one.
		map[string]any{
			"type":     "shadowsocks",
			"tag":      "shadowtls-ss-in",
			"listen":   "127.0.0.1",
			"network":  "tcp",
			"method":   inbound.Method,
			"password": inbound.ServerPSK,
		},
	}

	// sing-box rejects a ShadowTLS listener with no users. Until the first
	// grant and after the last removal, withdraw both halves of the pair.
	if len(stUsers) == 0 {
		inbounds = []any{}
	}
	doc := map[string]any{
		"log":       map[string]any{"level": "warn", "timestamp": true},
		"inbounds":  inbounds,
		"outbounds": []any{map[string]any{"type": "direct", "tag": "direct"}},
	}
	if statsListen != "" {
		doc["experimental"] = map[string]any{
			"v2ray_api": map[string]any{
				"listen": statsListen,
				"stats":  map[string]any{"enabled": true, "users": ids},
			},
		}
	}

	return json.MarshalIndent(doc, "", "  ")
}

// renderShadowsocksConfig builds the sing-box config for a shadowsocks (SS2022)
// inbound served by the sing-box engine (engine-choice). No TLS - SS carries its
// own AEAD encryption. Multi-user: a server-level iPSK (password) plus per-user
// uPSKs (users[].password), each derived from the user's xray UUID via
// core.DeriveSsPassword so the key matches the panel URI and the xray SS adapter.
//
// With ssmListen set the inbound is managed: its users are not in the file but
// handed to the running process over the ssm-api service (A-119, 22.10), which
// also counts their bytes, so no v2ray_api is drawn then. Verified live on the
// pinned 1.13.14: a user added over POST /server/v1/users connects, another
// user's open stream survives it, and GET /server/v1/stats counts by username.
func renderShadowsocksConfig(statsListen, ssmListen string, inbound InboundConfig, users map[string]userEntry) ([]byte, error) {
	ids := sortedIDs(users)
	sbUsers := make([]sbUser, 0, len(ids))
	for _, id := range ids {
		sbUsers = append(sbUsers, sbUser{
			Name:     id,
			Password: core.DeriveSsPassword(users[id].Password, inbound.Method),
		})
	}

	in := sbInbound{
		Type:       "shadowsocks",
		Tag:        "ss-in",
		Listen:     "0.0.0.0",
		ListenPort: inbound.ListenPort,
		Method:     inbound.Method,
		Password:   inbound.ServerPSK,
		Users:      sbUsers,
	}
	cfg := sbConfig{
		Log:       sbLog{Level: "warn", Timestamp: true},
		Outbounds: []sbOutbound{{Type: "direct", Tag: "direct"}},
	}
	if ssmListen != "" {
		host, port, err := net.SplitHostPort(ssmListen)
		if err != nil {
			return nil, fmt.Errorf("ssm-api listen %q: %w", ssmListen, err)
		}
		p, err := strconv.Atoi(port)
		if err != nil {
			return nil, fmt.Errorf("ssm-api listen %q: %w", ssmListen, err)
		}
		in.Managed = true
		in.Users = []sbUser{}
		cfg.Services = []sbService{{Type: "ssm-api", Listen: host, ListenPort: p, Servers: map[string]string{"/": "ss-in"}}}
		statsListen = ""
	}
	cfg.Inbounds = []sbInbound{}
	if ssmListen != "" || len(sbUsers) > 0 || !strings.HasPrefix(inbound.Method, "2022-") {
		cfg.Inbounds = append(cfg.Inbounds, in)
	}

	if statsListen != "" {
		cfg.Experimental = &sbExperimental{
			V2RayAPI: &sbV2RayAPI{
				Listen: statsListen,
				Stats:  sbStats{Enabled: true, Users: ids},
			},
		}
	}

	return json.MarshalIndent(cfg, "", "  ")
}
