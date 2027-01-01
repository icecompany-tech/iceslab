// Package xray implements CoreAdapter for Xray-core. Slice 17 ships VLESS +
// REALITY support via the config-restart pattern: every AddUser / RemoveUser
// regenerates `config.json` and restarts the xray subprocess. Brief downtime
// per mutation (~1s) is acceptable for the initial multi-core release.
//
// A future Phase 3 slice may switch to gRPC `proxyman.HandlerService.AlterInbound`
// for live user management with no restart, once we vendor the proto types.
package xray

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/node/internal/atomicfile"
	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

// buildPolicyRules turns the node-level policy into xray routing rules.
//
// The translation is the whole reason the policy travels as a model instead of
// as xray JSON: the same `{match, action}` has to come out as routing rules
// here and as iptables on an AmneziaWG node, and only the engine knows how.
//
// An action this core cannot name is an ERROR, not a skipped rule. A policy
// that silently loses one line is the worst outcome available: the operator
// sees the rule in the panel, the node reports success, and traffic goes
// somewhere else. Refusing keeps the running config and hands the reason back
// to the panel, which is the only place anyone will read it.
func buildPolicyRules(rules []dto.NodePolicyRule) ([]any, error) {
	out := make([]any, 0, len(rules))
	for i, r := range rules {
		tag, err := policyOutboundTag(r.Action)
		if err != nil {
			return nil, fmt.Errorf("policy rule %d: %w", i, err)
		}
		rule := map[string]any{"type": "field", "outboundTag": tag}
		if len(r.Match.Domain) > 0 {
			rule["domain"] = geoEntries(r.Match.Domain)
		}
		if len(r.Match.IP) > 0 {
			rule["ip"] = geoEntries(r.Match.IP)
		}
		if r.Match.Port != "" {
			rule["port"] = r.Match.Port
		}
		if len(r.Match.Protocol) > 0 {
			rule["protocol"] = r.Match.Protocol
		}
		if r.Match.Network != "" {
			rule["network"] = r.Match.Network
		}
		// A-277: into a cascade, only the users its door lets through (the
		// panel's entry gate); the rest go on down the list. Above the doors
		// with no user, the rule took a squad the cascade was switched off
		// for into it. Empty never reaches here (fitCascadeExits).
		if (r.Action.Kind == dto.PolicyActionCascade || r.Action.Kind == dto.PolicyActionBlockUsers) && len(r.Action.Users) > 0 {
			rule["user"] = r.Action.Users
		}
		out = append(out, rule)
	}
	return out, nil
}

// renderDnsSection turns the node's resolver setting into xray's top-level
// `dns` block.
//
// The setting belongs to the NODE, and the reason is right here: the section is
// one per PROCESS, and this process is one per node. It first shipped on the
// inbound, which put a process-wide resolver behind a per-profile switch, so two
// profiles on one node could ask for different resolvers. The node then had to
// refuse such a config and the panel had to guard the save that would create it;
// moving the setting up one level deletes the question instead of answering it.
//
// Nil when nobody asked; the render then uses defaultDnsSection (E37).
func renderDnsSection(chosen *dto.DnsCfg) map[string]any {
	if chosen == nil {
		return nil
	}

	servers := make([]any, 0, len(chosen.Servers))
	for _, s := range chosen.Servers {
		// A resolver with no scoping renders as a bare string, which is the
		// shape xray uses for a plain fallback. Emitting the object form with
		// empty fields also works, but the config an operator opens should look
		// like the ones in the documentation.
		if len(s.Domains) == 0 && len(s.ExpectIPs) == 0 && !s.SkipFallback {
			servers = append(servers, s.Address)
			continue
		}
		entry := map[string]any{"address": s.Address}
		if len(s.Domains) > 0 {
			entry["domains"] = geoEntries(s.Domains)
		}
		if len(s.ExpectIPs) > 0 {
			entry["expectIPs"] = geoEntries(s.ExpectIPs)
		}
		if s.SkipFallback {
			entry["skipFallback"] = true
		}
		servers = append(servers, entry)
	}

	out := map[string]any{"servers": servers}
	if chosen.QueryStrategy != "" {
		out["queryStrategy"] = chosen.QueryStrategy
	}
	if chosen.DisableCache {
		out["disableCache"] = true
	}
	return out
}

// sameDns compares two resolver settings by their rendered form: the structs
// carry slices, so == will not do, and a push that repeats the same setting has
// to be a no-op rather than a restart.
func sameDns(a, b *dto.DnsCfg) (bool, error) {
	ja, err := json.Marshal(a)
	if err != nil {
		return false, err
	}
	jb, err := json.Marshal(b)
	if err != nil {
		return false, err
	}
	return string(ja) == string(jb), nil
}

// policyOutboundTag maps a destination to the outbound that reaches it here.
// The tags are the ones this file emits: "direct" (freedom), "blocked"
// (blackhole), "warp" (the wireguard outbound, present only when the node has
// WARP provisioned). A cascade exit is named by the PANEL, which authored the
// fragments those outbounds come from, so it passes through untouched and an
// exit that is not in the config fails `xray -test` before anything is swapped.
func policyOutboundTag(a dto.NodePolicyAction) (string, error) {
	switch a.Kind {
	case dto.PolicyActionDirect:
		return "direct", nil
	case dto.PolicyActionBlock:
		return "blocked", nil
	case dto.PolicyActionBlockUsers:
		if a.Exit != "" || len(a.Users) == 0 {
			return "", errors.New("scoped denial needs users and no exit")
		}
		for _, user := range a.Users {
			if !canonicalSourceUUID(user) {
				return "", errors.New("scoped denial has invalid user")
			}
		}
		return "blocked", nil
	case dto.PolicyActionWarp:
		return "warp", nil
	case dto.PolicyActionCascade:
		if a.Exit == "" {
			return "", errors.New("cascade action carries no exit name")
		}
		return a.Exit, nil
	case "":
		return "", errors.New("action has no kind")
	default:
		return "", fmt.Errorf("unknown action kind %q", a.Kind)
	}
}

// InboundConfig is the static part of the Xray config, generated once from
// admin settings (slice 23 will move these into the inbounds table) and kept
// constant across user mutations.
type InboundConfig struct {
	// ID is the panel's binding id, the key the adapter holds it under; empty
	// for the install-time inbound. A user scoped to inbounds (A-022) is
	// rendered on the ones whose ID they name.
	ID string

	// Tag uniquely identifies the inbound inside Xray. Default: "vless-in".
	Tag string

	// ListenHost is the bind address. Default: "0.0.0.0".
	ListenHost string

	// ListenPort is the public TCP port for VLESS+REALITY. Default: 443.
	ListenPort int

	// REALITY settings, interface-level, not per-user. Slice 23 moves
	// these into the inbounds table and lets the admin edit them.
	RealityDest        string   // e.g. "www.cloudflare.com:443"
	RealityServerNames []string // e.g. ["www.cloudflare.com"]
	RealityPrivateKey  string   // x25519 private key (paired pubkey advertised in URI)
	RealityShortIDs    []string // hex strings, max 16 chars each

	// B3 REALITY extras. RealityXver (0|1|2) is the protocol version mirrored
	// to the upstream dest; 0 (default) renders as before. RealityMaxTimeDiff
	// (ms) caps the client/node clock skew REALITY tolerates; 0 (default) omits
	// the field and leaves xray-core's built-in value.
	RealityXver        int
	RealityMaxTimeDiff int

	// G probe resistance. Rate-limit (bytes/sec) for UNVERIFIED REALITY
	// fallback connections: a scanner that fails REALITY auth is forwarded to
	// the target throttled, so it sees a slow site, not a full-speed proxy.
	// 0 (default) omits the field and renders byte-identically to pre-G.
	RealityLimitFallbackUploadBytesPerSec   int
	RealityLimitFallbackDownloadBytesPerSec int

	// RealityMode (K9-B) selects how REALITY borrows a TLS identity:
	//   - "" / "steal-others": dest = an external camouflage site (default;
	//     works outside RU but SNI-IP-mismatches under RU-DPI).
	//   - "self-steal": dest = the node's own loopback TLS fallback
	//     (selfStealAddr) + serverNames = the node's domain, so SNI and IP are
	//     consistent. The adapter runs that fallback (see selfsteal.go) and
	//     withDefaults rewrites RealityDest to it.
	RealityMode string

	// RealityFallbackUpstream (G1) is the real site the self-steal local TLS
	// fallback reverse-proxies probe requests to, so a deep prober sees genuine
	// content instead of the stub landing page. Empty = static landing (the
	// default). Only meaningful when RealityMode is self-steal.
	RealityFallbackUpstream string

	// Flow controls Vision (xtls-rprx-vision) on the client side; empty disables.
	Flow string

	// ApiPort is the loopback port the gRPC StatsService listens on. Default
	// 8080. Slice 24c, adapter shells out to `xray api statsquery
	// -server 127.0.0.1:<ApiPort>` to read+drain per-user byte counters.
	// MUST stay on 127.0.0.1 (renderConfig hardcodes the listen host),
	// exposing it externally would let anyone read+reset all counters.
	ApiPort int

	// Network is the stream transport. Empty/"raw" → REALITY canonical.
	// Slice 24c part 2 adds `xhttp`/`ws`/`grpc`/`httpupgrade`/`kcp` branches,
	// Vision flow is incompatible with all but `raw`/`xhttp`; the operator
	// is responsible for aligning Flow with Network at form level.
	Network string

	// Path is used by `ws`, `xhttp`, `httpupgrade` transports. Default "/".
	Path string

	// HostHeader overrides the Host header for `ws`/`xhttp`/`httpupgrade`.
	// Empty → use the connect host as Host.
	HostHeader string

	// ServiceName is required when Network is `grpc` (the gRPC service
	// identifier the inbound listens on).
	ServiceName string

	// Subprotocol carries which Xray-core protocol the user-facing inbound
	// runs: "vless" (default) or "trojan". Slice 24c part 3, same REALITY
	// stack drives both, only the inbound's `protocol` and `clients` shape
	// differ. Trojan password reuses user.xrayUuid (set on the client side
	// of the panel; on the agent's renderConfig we map xrayClient.ID into
	// `password` for trojan instead of `id` for vless).
	Subprotocol string

	// Security is the stream security layer: "reality" (default / empty),
	// "none" (plain transport, e.g. ws/httpupgrade behind a CDN that terminates
	// TLS, or local testing), or "tls" (node-terminated TLS with an operator-
	// supplied cert). When "none" the Reality* fields are not required; when
	// "tls" the TLS* fields below are required and Reality* are ignored.
	Security string

	// TLS settings (Security == "tls"). Cert + key are PEM, embedded inline in
	// tlsSettings.certificates (no ACME on the node).
	TLSServerName string
	TLSCert       string
	TLSKey        string

	// B3 TLSRejectUnknownSni: when true, reject TLS handshakes whose SNI
	// matches no served server name. false (default) leaves the field off, so
	// pre-B3 configs render identically.
	TLSRejectUnknownSni bool

	// B3 XHTTP knobs (Network == "xhttp"). XhttpMode is the packet framing:
	// "" / "auto" (default) lets xray pick; "packet-up" / "stream-up" /
	// "stream-one" force a specific mode. XhttpPaddingBytes is a request-padding
	// byte range (e.g. "100-1000"); empty (default) disables padding.
	XhttpMode         string
	XhttpPaddingBytes string

	// B3 GrpcMultiMode (Network == "grpc"): multiplex several gRPC streams per
	// connection. false (default) keeps the single-stream behaviour.
	GrpcMultiMode bool

	// Bk-170: the listening socket's options, on any transport (streamSettings.
	// sockopt, read off Xray-core v26.3.27, transport/internet/system_listener.go
	// and sockopt_linux.go). Zero leaves the core defaults on transports
	// other than XHTTP, whose server sockets require fixed values.
	// TCPUserTimeout is in milliseconds, the two keepalive values in seconds.
	TCPUserTimeout       int
	TCPKeepAliveIdle     int
	TCPKeepAliveInterval int

	// Warp is the optional Cloudflare WARP egress (per-node egress v1). When
	// non-nil, renderConfig adds a `wireguard` outbound to WARP and routes this
	// inbound's user traffic through it instead of `direct`. nil = direct egress
	// (default). See docs/studies/STUDY-warp-native.md.
	Warp *WarpConfig
}

// WarpConfig holds Cloudflare WARP egress credentials from a wgcf-style device
// registration, provisioned by the panel. PublicKey/Endpoint/MTU fall back to
// Cloudflare's well-known defaults when empty. Reserved is the account client_id
// as a 3-byte array (required in some regions); empty or exactly 3 bytes. The
// json tags let this type double as the panel-pushed wire shape (inbound.warp).
type WarpConfig struct {
	SecretKey string   `json:"secretKey"`
	Address   []string `json:"address"`
	PublicKey string   `json:"publicKey,omitempty"`
	Endpoint  string   `json:"endpoint,omitempty"`
	Reserved  []int    `json:"reserved,omitempty"`
	MTU       int      `json:"mtu,omitempty"`
}

const (
	// warpDefault* are Cloudflare WARP's well-known peer parameters (see study).
	warpDefaultPublicKey = "bmXOC+F1FxEMF9dyiK2H5/1SUtzH0JuVo51h2wPfgyo="
	warpDefaultEndpoint  = "162.159.192.1:2408"
	warpDefaultMTU       = 1280
)

func (c *InboundConfig) withDefaults() InboundConfig {
	out := *c
	if out.Tag == "" {
		out.Tag = "vless-in"
	}
	if out.ListenHost == "" {
		out.ListenHost = "0.0.0.0"
	}
	if out.ListenPort == 0 {
		out.ListenPort = 443
	}
	// Empty Flow is intentional for non-raw transports (xhttp/ws/grpc/kcp/
	// httpupgrade), Vision only works with raw (TCP). Earlier versions
	// forced empty → "xtls-rprx-vision" as a default, which broke xhttp:
	// xray rejected clients with "client flow is empty" because the server
	// account had Vision flow set while the client (xhttp transport)
	// connected without it. Trust the panel-side value as-is.

	// Existing profiles may omit all or some socket options. Keep explicit
	// values so the final check can refuse conflicts instead of hiding them.
	if isXHTTP(out.Network) {
		out.Network = "xhttp"
		if out.TCPUserTimeout == 0 {
			out.TCPUserTimeout = xhttpUserTimeout
		}
		if out.TCPKeepAliveIdle == 0 {
			out.TCPKeepAliveIdle = xhttpKeepAliveIdle
		}
		if out.TCPKeepAliveInterval == 0 {
			out.TCPKeepAliveInterval = xhttpKeepAliveInterval
		}
	}
	if out.ApiPort == 0 {
		out.ApiPort = 8080
	}
	// K9-B self-steal: REALITY's dest is the node's own loopback TLS fallback,
	// regardless of what (if anything) the panel sent for RealityDest.
	if out.RealityMode == selfStealModeValue {
		out.RealityDest = selfStealAddr
	}
	return out
}

// Subprotocols of the user-facing inbound, as the panel's schema names them.
// socks and http are the Telegram entries (2026-09-23): plain SOCKS5 and HTTP
// CONNECT, a login per user, no TLS and no transport.
const (
	subprotocolSocks = "socks"
	subprotocolHTTP  = "http"
)

// validateSubprotocol refuses a subprotocol this agent does not render.
//
// ⚠ Refusing is the whole point. userInboundProtocol falls through to vless for
// anything it does not know, so an unknown name would come up as a VLESS
// inbound on that port: a door of the wrong kind that loads cleanly. It is
// called before the inbound is stored, so a refused one never reaches the
// render of the others.
func (c *InboundConfig) validateSubprotocol() error {
	switch c.Subprotocol {
	case "", "vless", "trojan", "vmess", subprotocolSocks, subprotocolHTTP:
		return nil
	default:
		return fmt.Errorf("unknown xray subprotocol %q", c.Subprotocol)
	}
}

// isPlain reports a subprotocol with a login per user and nothing else: no
// REALITY, no TLS, no transport. xray serves these through proxy/socks and
// proxy/http, which are NOT user managers (Xray-core v26.3.27 proxy/proxy.go:77),
// so `api adu`/`rmu` cannot change who is on them; the adapter replaces the
// whole inbound instead (see refreshPlainInbounds).
func (c *InboundConfig) isPlain() bool {
	return c.Subprotocol == subprotocolSocks || c.Subprotocol == subprotocolHTTP
}

func (c *InboundConfig) validate() error {
	if err := c.validateSubprotocol(); err != nil {
		return err
	}
	// Telegram dials these without TLS and without a transport. An empty
	// Security means REALITY in this agent, so "none" is required in so many
	// words rather than assumed.
	if c.isPlain() {
		if c.Security != "none" {
			return fmt.Errorf("subprotocol %s takes security none only, got %q", c.Subprotocol, c.Security)
		}
		if c.Network != "" && c.Network != "raw" && c.Network != "tcp" {
			return fmt.Errorf("subprotocol %s takes network raw only, got %q", c.Subprotocol, c.Network)
		}
		return nil
	}
	// WARP egress is orthogonal to inbound security, so validate it first.
	if c.Warp != nil {
		if c.Warp.SecretKey == "" {
			return errors.New("Warp.SecretKey is required when WARP egress is enabled")
		}
		if len(c.Warp.Address) == 0 {
			return errors.New("Warp.Address must have at least one entry")
		}
		if len(c.Warp.Reserved) != 0 && len(c.Warp.Reserved) != 3 {
			return errors.New("Warp.Reserved must be empty or exactly 3 bytes")
		}
	}
	// security="none" is a plain transport (CDN-fronted ws/httpupgrade or local
	// testing) with no REALITY material to validate.
	if c.Security == "none" {
		return nil
	}
	// security="tls" terminates TLS on the node with an operator-supplied cert.
	if c.Security == "tls" {
		if c.TLSCert == "" || c.TLSKey == "" {
			return errors.New("TLSCert and TLSKey are required for tls security")
		}
		return nil
	}
	if c.RealityPrivateKey == "" {
		return errors.New("RealityPrivateKey is required")
	}
	if len(c.RealityServerNames) == 0 {
		return errors.New("RealityServerNames must have at least one entry")
	}
	if len(c.RealityShortIDs) == 0 {
		return errors.New("RealityShortIDs must have at least one entry")
	}
	// K9-B self-steal: RealityDest is the node's own loopback TLS fallback,
	// supplied by withDefaults (selfStealAddr). The panel needn't send a dest,
	// and the loopback/SSRF guard below is intentionally bypassed: this
	// loopback target is our managed fallback, not an operator-pointed host.
	if c.RealityMode == selfStealModeValue {
		return nil
	}
	if c.RealityDest == "" {
		return errors.New("RealityDest is required")
	}
	// REALITY connects to RealityDest as the upstream fallback. A panel that
	// sets this to "127.0.0.1:22" or an internal RFC1918 address turns the
	// node into an SSRF gadget, anyone holding a REALITY URI can probe the
	// node's localhost or private LAN. Refuse loopback / link-local / private
	// destinations; production REALITY always points at a public Internet
	// camouflage host (e.g. www.cloudflare.com:443).
	if err := validateRealityDest(c.RealityDest); err != nil {
		return fmt.Errorf("RealityDest: %w", err)
	}
	return nil
}

func validateRealityDest(dest string) error {
	host, port, err := net.SplitHostPort(dest)
	if err != nil {
		return fmt.Errorf("must be host:port, got %q: %w", dest, err)
	}
	if host == "" || port == "" {
		return fmt.Errorf("host and port both required, got %q", dest)
	}
	// Hostnames are accepted (operator's typical case). When the value
	// parses as an IP literal, reject any that resolve to an unroutable or
	// internal block.
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
			ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			return fmt.Errorf("IP %s is loopback/private/link-local, refuse to use as REALITY fallback", host)
		}
	}
	return nil
}

// xrayClient is WHO a user is, and nothing about how they are served.
//
// It used to carry Flow as well, filled once at AddUser time from the inbound
// the agent had booted with. Two things were wrong with that. The boot inbound
// is not the applied one (ApplyInbound stores an identified inbound in the map
// and leaves cfg.Inbound alone), so on a normal install the field was the empty
// string and Vision never reached anybody. And a user is added to EVERY inbound
// this node serves, while Vision is only legal on raw - so one value per user
// cannot be right when a node carries raw and xhttp side by side.
//
// Flow is a property of the inbound, so it is now read from the inbound at
// render time; see buildUserInboundSettings.
type xrayClient struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	// Login is the user's panel username, the name a person types into a
	// SOCKS5 or HTTP proxy. Those two carry no email field (xray
	// infra/conf/socks.go:14, http.go:14), and xray keys their per-user
	// counters by the login instead (proxy/socks/protocol.go:162,
	// proxy/http/server.go:131), so GetStats folds a login's counters back
	// into the user's id. Empty for a panel that does not send it: such a user
	// gets no socks/http account rather than an account with an empty name.
	Login string `json:"-"`
	// Inbounds: the panel ids of the inbounds this user is on, sorted and
	// comma-joined, so the struct stays comparable. Empty is every inbound,
	// what a panel that names none means (A-022).
	Inbounds string `json:"-"`
	// SourceIPv4 is an explicitly configured local egress IP for one binding.
	SourceIPv4 string `json:"-"`
}

// servesOn: the user belongs on this inbound.
func (c xrayClient) servesOn(in InboundConfig) bool {
	if c.Inbounds == "" {
		return true
	}
	for _, id := range strings.Split(c.Inbounds, ",") {
		if id == in.ID {
			return true
		}
	}
	return false
}

// usersFor is the users of one inbound, in the order given.
func usersFor(in InboundConfig, users []xrayClient) []xrayClient {
	out := make([]xrayClient, 0, len(users))
	for _, u := range users {
		if u.servesOn(in) {
			out = append(out, u)
		}
	}
	return out
}

// plainAccounts are the users that can hold a socks/http account: the ones
// with a login.
func plainAccounts(users []xrayClient) []xrayClient {
	out := make([]xrayClient, 0, len(users))
	for _, u := range users {
		if u.Login != "" {
			out = append(out, u)
		}
	}
	return out
}

// CascadeFragments are the extra xray config pieces a cascade hop contributes,
// generated panel-side (C2 buildCascadeConfigs) and pushed to the node alongside
// the inbound config:
//   - Inbounds:     the link-IN inbound (transit/exit nodes receive the prev hop)
//   - Outbounds:    the link-OUT outbound (entry/transit nodes dial the next hop)
//   - RoutingRules: per-role rules (entry: user->link-out; transit: link-in->
//     link-out; exit: link-in->direct). Appended AFTER the base rules so the
//     DNS-hijack and BitTorrent/SMTP block rules still take precedence, and cut
//     in two around the node policy (cutCascadeRulesAtTheFirstDoor).
//
// Each element is a raw JSON object so the panel owns the exact xray shape and
// the node-agent stays protocol-agnostic. Nil/empty = a non-cascade node, in
// which case renderConfig output is byte-identical to before this feature.
type CascadeFragments struct {
	Inbounds     []json.RawMessage `json:"inbounds"`
	Outbounds    []json.RawMessage `json:"outbounds"`
	RoutingRules []json.RawMessage `json:"routingRules"`
	// LinkIngressPort is the inter-hop link-IN port this node listens on (the
	// previous hop dials it). The node-agent opens UFW for it; renderConfig
	// ignores these two fields (the port already lives inside the Inbounds JSON).
	// 0 on the entry hop (no link-in).
	LinkIngressPort int `json:"linkIngressPort,omitempty"`
	// LinkAllowFrom is the source IP/CIDR/host allowed to reach LinkIngressPort
	// (the previous hop's address). Empty -> the agent opens the port to anywhere.
	LinkAllowFrom []string `json:"linkAllowFrom,omitempty"`
	// Observatory is the optional top-level `observatory` block a latency-
	// balanced ("auto") entry uses to probe its link-out outbounds by RTT. nil on
	// a plain single-exit cascade, so the config stays byte-identical then.
	Observatory json.RawMessage `json:"observatory,omitempty"`
	// Balancers are the optional `routing.balancers` entries a balanced entry
	// exposes; its user routing rule targets one via `balancerTag` (instead of a
	// fixed `outboundTag`), so xray picks the lowest-ping exit per connection.
	Balancers []json.RawMessage `json:"balancers,omitempty"`
}

// The two names one direction's way out has in xray (A-108): the legacy
// drawing, where xray dials the leg itself, and the hand-over, where it passes
// the direction to the chain process over loopback socks. Mirrors dirOutTag and
// chainOutTag in the panel's cascade.config.ts.
var (
	legacyExitRe   = regexp.MustCompile(`^cascade-link-out-d(\d+)-0$`)
	handoverExitRe = regexp.MustCompile(`^cascade-link-out-chain-d(\d+)$`)
)

// fitCascadeExits gives every cascade rule of the policy the name of the way
// out THIS render draws, by what is in the cascade outbounds rather than by
// what the push said (A-108). The panel names the hand-over when it sends a
// chain; a chain the agent refused with none accepted before leaves xray on
// the legacy drawing, and the rule would point at an outbound the config does
// not have: `xray -test` then refuses the whole push, the users' inbounds with
// it. So the name the panel sent is kept when it is drawn, swapped for the
// same direction's other name when that one is. If neither is drawn,
// keep an explicit user scope closed at this position in the rule list.
// Legacy rules without a user list retain the original omission behaviour.
//
// It returns the rules it left out too (A-232): the render logs them and hands
// them to the node's report from this one call, so the journal, the report and
// the config cannot disagree.
func fitCascadeExits(rules []dto.NodePolicyRule, cascade *CascadeFragments) ([]dto.NodePolicyRule, []dto.PolicyNotDrawn) {
	drawn := drawnOutboundTags(cascade)
	out := make([]dto.NodePolicyRule, 0, len(rules))
	var dropped []dto.PolicyNotDrawn
	for _, r := range rules {
		// A-277: a list of who may take the way out that came empty would draw
		// as no `user` condition at all, which xray reads as everyone: the
		// leak the list exists to close. The panel never sends one; a rule
		// nobody may take is left out here too.
		if r.Action.Kind == dto.PolicyActionCascade && r.Action.Users != nil && len(r.Action.Users) == 0 {
			n := 0
			if m := legacyExitRe.FindStringSubmatch(r.Action.Exit); m != nil {
				n, _ = strconv.Atoi(m[1])
			} else if m := handoverExitRe.FindStringSubmatch(r.Action.Exit); m != nil {
				n, _ = strconv.Atoi(m[1])
			}
			dropped = append(dropped, dto.PolicyNotDrawn{Exit: r.Action.Exit, Direction: n})
			continue
		}
		if r.Action.Kind != dto.PolicyActionCascade || r.Action.Exit == "" || drawn[r.Action.Exit] {
			out = append(out, r)
			continue
		}
		other, direction := "", ""
		if m := legacyExitRe.FindStringSubmatch(r.Action.Exit); m != nil {
			other, direction = "cascade-link-out-chain-d"+m[1], m[1]
		} else if m := handoverExitRe.FindStringSubmatch(r.Action.Exit); m != nil {
			other, direction = "cascade-link-out-d"+m[1]+"-0", m[1]
		}
		if other == "" || !drawn[other] {
			n, _ := strconv.Atoi(direction)
			dropped = append(dropped, dto.PolicyNotDrawn{Exit: r.Action.Exit, Direction: n})
			if len(r.Action.Users) > 0 {
				// Retain the match and user gate. Changing the action kind to
				// block would lose its user condition in buildPolicyRules.
				// This local copy is for the current render only.
				r.Action.Exit = "blocked"
				out = append(out, r)
			}
			continue
		}
		r.Action.Exit = other
		out = append(out, r)
	}
	return out, dropped
}

func logDroppedCascadeRules(dropped []dto.PolicyNotDrawn) {
	for _, d := range dropped {
		// Not silent (A-232): the panel counts what it SENT, and only this
		// render knows the rule did not make it into the config. The render is
		// pure and has no logger of its own; the default one lands in the
		// agent's journal. The node's report carries the same list.
		slog.Default().Warn("xray: requested cascade exit is missing from the current drawing",
			"exit", d.Exit, "direction", d.Direction)
	}
}

func drawnOutboundTags(cascade *CascadeFragments) map[string]bool {
	drawn := map[string]bool{}
	if cascade == nil {
		return drawn
	}
	for _, raw := range cascade.Outbounds {
		var ob struct {
			Tag string `json:"tag"`
		}
		if json.Unmarshal(raw, &ob) == nil && ob.Tag != "" {
			drawn[ob.Tag] = true
		}
	}
	return drawn
}

// cascadeDrawingOf names the drawing these fragments are, by their outbounds:
// the chain hand-over, the legacy legs, or no way out of a cascade at all.
// The panel's cascadeXrayDrawingOf answers the same question about what it
// sends; this answers it about what this render took.
func cascadeDrawingOf(cascade *CascadeFragments) string {
	legacy := false
	for tag := range drawnOutboundTags(cascade) {
		if handoverExitRe.MatchString(tag) {
			return dto.PolicyDrawingHandover
		}
		if legacyExitRe.MatchString(tag) {
			legacy = true
		}
	}
	if legacy {
		return dto.PolicyDrawingLegacy
	}
	return dto.PolicyDrawingNone
}

// cutCascadeRulesAtTheFirstDoor splits the panel's cascade fragments where the
// operator's policy has to go.
//
// A cascade entry ships two widths of rule in one list. Some name a
// DESTINATION and are as narrow as routing gets here: the A4 grants, which read
// "this user, these domains, out this way", and the QUIC block. The rest name
// only a way out, "everything else goes into the link", and the last of them is
// a catch-all.
//
// The policy belongs between the two. Above the doors, or the entry's catch-all
// matches first and the policy never fires, which is the WARP bug all over
// again. Below the narrow ones, or a policy rule gated on nobody shadows a rule
// gated on one subscriber: that grant is something the operator SOLD, and it
// would die without a word, on a node that reports success and keeps passing
// traffic through the other door.
//
// The cut is a PREFIX, not a filter. Everything up to the first door stays
// above it and everything from the first door on stays below, so the fragments
// keep the exact order the panel printed them in and the concatenation is the
// original list. A narrow rule sitting after a door is already dead (the door
// matched first), so leaving it below costs nothing and buys the property that
// this function can never reorder anything.
func cutCascadeRulesAtTheFirstDoor(rules []json.RawMessage) (aboveThePolicy, doors []json.RawMessage) {
	for i, raw := range rules {
		if isDoorRule(raw) {
			return rules[:i], rules[i:]
		}
	}
	return rules, nil
}

// isDoorRule reports whether a routing rule says nothing about WHERE the traffic
// is headed and only names the way out.
//
// The destination matchers are what make a rule narrow: domain, ip, port,
// protocol. A rule carrying one of them is about some part of the internet. A
// rule carrying none is about everything, and among the cascade fragments that
// is always a door: user traffic into the link, the per-direction selector, the
// balancer, link-in straight out at a direction's node.
//
// `network` and the gates on WHO (vlessRoute, user, inboundTag) deliberately do
// not count. The entry's catch-all carries `network: "tcp,udp"` and the
// direction rules carry a vlessRoute, and both of those are doors.
//
// A fragment this cannot read is treated as a door, which is exactly where
// every fragment went before this existed. The node keeps these opaque on
// purpose, and the core's own `-test` has the last word on a shape we cannot
// parse.
func isDoorRule(raw json.RawMessage) bool {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return true
	}
	for _, matcher := range []string{"domain", "ip", "port", "protocol"} {
		if _, named := fields[matcher]; named {
			return false
		}
	}
	return true
}

// renderConfig produces a complete Xray config.json blob for the given users.
// Marshaled as indented JSON for human-readability when an operator needs to
// inspect what the adapter wrote. Thin wrapper over renderConfigWithCascade for
// the non-cascade path.
//
// Slice 24c, per-user stats. The config now wires up Xray's StatsService:
//
//   - `stats: {}` enables internal counter collection
//   - `policy.levels."0".statsUserUplink/Downlink: true` tells Xray to count
//     bytes per client (Xray uses the client's `email` field as the stat key,
//     and we set email = userId so panel can correlate)
//   - A dedicated `api` inbound on 127.0.0.1:8080 (loopback only) exposes
//     the gRPC StatsService, the adapter shells out to `xray api statsquery
//     -server 127.0.0.1:8080 -pattern user -reset` to read+drain counters.
//   - A `routing.rules` entry pins traffic from the api inbound to the api
//     outbound; without it Xray would refuse the loopback management calls.
//
// The api inbound MUST stay on 127.0.0.1, exposing it externally would
// give anyone the ability to read all traffic counters and reset them.
func renderConfig(inbound InboundConfig, users []xrayClient) ([]byte, error) {
	return renderConfigWithCascade(inbound, users, nil)
}

// renderConfigWithCascade renders ONE user inbound; renderMultiConfig renders
// several. Kept as a thin wrapper so the many existing call sites and tests
// that deal with a single inbound stay unchanged.
func renderConfigWithCascade(inbound InboundConfig, users []xrayClient, cascade *CascadeFragments) ([]byte, error) {
	return renderMultiConfig([]InboundConfig{inbound}, users, cascade, inbound.withDefaults().ApiPort, nil, nil)
}

// renderConfigWithCascade is renderConfig plus optional cascade fragments (C3).
// When cascade is nil the output is byte-identical to the pre-cascade config.
// renderMultiConfig renders N user-facing inbounds into one xray config.
//
// One process, not one per inbound: two xray instances on a node would fight
// over the stats API port and the config path, and each would carry its own
// copy of the user list. The core is built to serve several inbounds, so this
// follows its grain.
//
// Every inbound needs a UNIQUE tag and port, or xray refuses the whole config
// and the node loses ALL of them rather than the one that clashed. The tag is
// derived from the panel's inbound id (see Adapter.inbounds), so it is stable
// across pushes - traffic counters are tagged with it.
//
// The same user list is served on every inbound: a user's access is decided by
// the panel when it pushes bindings, not by which door they walk through.
// An EMPTY list is legal and means "this node serves nobody": the panel removed
// the last inbound. Refusing to render that was a real failure - the render
// errored, the old config stayed on disk, and the core kept serving the inbound
// the operator had just deleted (field, 2026-08-10). `apiPort` carries the
// process-level identity that would otherwise come from the first inbound, so
// the management inbound survives having no user inbounds to sit beside.
func renderMultiConfig(
	inboundCfgs []InboundConfig,
	users []xrayClient,
	cascade *CascadeFragments,
	apiPort int,
	policy []dto.NodePolicyRule,
	dns *dto.DnsCfg,
) ([]byte, error) {
	return renderMultiConfigInto(inboundCfgs, users, cascade, apiPort, policy, dns, "", nil)
}

// renderMultiConfigInto is renderMultiConfig that also hands back, through
// `report`, what the render did with the node policy (A-232): the drawing and
// the cascade rules it left out, from the very call that left them out. The
// caller keeps it only once xray has accepted the config.
func renderMultiConfigInto(
	inboundCfgs []InboundConfig,
	users []xrayClient,
	cascade *CascadeFragments,
	apiPort int,
	policy []dto.NodePolicyRule,
	dns *dto.DnsCfg,
	torrentWebhook string,
	report **dto.PolicyDrawn,
) ([]byte, error) {
	source, err := drawSourceEgress(inboundCfgs, users, cascade, policy)
	if err != nil {
		return nil, err
	}
	inbounds := make([]any, 0, len(inboundCfgs)+1)
	seenTags := make(map[string]struct{}, len(inboundCfgs))
	seenPorts := make(map[int]struct{}, len(inboundCfgs))
	var cfg InboundConfig
	for _, ib := range inboundCfgs {
		if err := ib.validate(); err != nil {
			return nil, err
		}
		cfg = ib.withDefaults()
		// Reject a clash here, with a message naming it, rather than handing
		// xray a config it rejects wholesale with a parser error.
		if _, dup := seenTags[cfg.Tag]; dup {
			return nil, fmt.Errorf("render xray config: duplicate inbound tag %q", cfg.Tag)
		}
		if _, dup := seenPorts[cfg.ListenPort]; dup {
			return nil, fmt.Errorf("render xray config: two inbounds on port %d", cfg.ListenPort)
		}
		seenTags[cfg.Tag] = struct{}{}
		seenPorts[cfg.ListenPort] = struct{}{}
		// ⚠ A socks or http inbound with nobody on it is NOT rendered. xray's
		// http inbound asks for a password only when it has accounts
		// (proxy/http/server.go:125), so an empty one is an open proxy on the
		// internet. socks with an empty list happens to refuse everyone, and is
		// left out too, so the rule is one rule.
		ibUsers := usersFor(cfg, users)
		if cfg.isPlain() && len(plainAccounts(ibUsers)) == 0 {
			continue
		}
		inbounds = append(inbounds, userInboundEntry(cfg, ibUsers))
	}

	// One management inbound for the whole process, not one per user inbound:
	// the stats API is per-core. The port is install-time identity, so it comes
	// from the caller rather than from an inbound - with no inbounds left there
	// would be none to read it from, and guessing the default would silently
	// break stats on a node whose operator moved the port.
	if apiPort == 0 {
		apiPort = cfg.ApiPort
	}
	inbounds = append(inbounds, map[string]any{
		"tag":      "api-in",
		"listen":   "127.0.0.1",
		"port":     apiPort,
		"protocol": "dokodemo-door",
		"settings": map[string]any{
			"address": "127.0.0.1",
		},
	})

	// Outbounds, slice 24c part 2:
	//   - `direct` (freedom): default exit
	//   - `dns-out`: DNS server outbound, routing rule below pins all
	//     `protocol: dns` traffic here so client DNS queries don't leak
	//     out via `direct` and reveal real destinations to the resolver
	//   - `blocked` (blackhole): drop target for BLOCK rules
	ipv6 := nodeHasIPv6()
	outbounds := []any{
		map[string]any{
			"protocol": "freedom",
			"tag":      "direct",
			// Names are resolved by the core's own `dns` section, not the host's.
			// Without this freedom is AsIs: it hands the domain to the system
			// resolver, and the dns section served routing alone. E37 on nl-01
			// was exactly that resolver dying, and a dns section in the config
			// would not have saved a single connection. The same family choice as
			// the default section's queryStrategy, and also when the panel named
			// the resolver: named means meant to be used.
			"settings": map[string]any{
				"domainStrategy": core.ResolveStrategy(ipv6),
			},
			"streamSettings": map[string]any{
				"sockopt": map[string]any{
					// BBR congestion control, measurably better throughput
					// on lossy networks (5-30% in our prod-runs). Requires
					// `net.core.default_qdisc=fq` + `net.ipv4.tcp_congestion
					// _control=bbr` in sysctl on the node, install-iceslab-node.sh
					// sets these (slice 23.1).
					"tcpCongestion": "bbr",
					"tcpFastOpen":   true,
				},
			},
		},
		map[string]any{"protocol": "dns", "tag": "dns-out"},
		map[string]any{"protocol": "blackhole", "tag": "blocked"},
	}
	outbounds = append(outbounds, source.outbounds...)

	torrentRule := map[string]any{"type": "field", "protocol": []string{"bittorrent"}, "outboundTag": "blocked"}
	if torrentWebhook != "" {
		torrentRule["webhook"] = map[string]any{"url": torrentWebhook}
	}
	rules := []any{
		// Loopback management: api inbound traffic only ever talks
		// to the api outbound (the StatsService).
		map[string]any{
			"type":        "field",
			"inboundTag":  []string{"api-in"},
			"outboundTag": "api",
		},
	}
	rules = append(rules, source.dnsBlocks...)
	rules = append(rules, []any{
		// DNS hijack protection, route all DNS-protocol traffic to
		// the dns-out outbound so the upstream resolver can't see the
		// client's real IP.
		map[string]any{
			"type":        "field",
			"protocol":    []string{"dns"},
			"outboundTag": "dns-out",
		},
		// BLOCK rules, slice 24c part 2 anti-abuse:
		//   - BitTorrent: most VPS providers' AUP forbids it; one
		//     subscriber's torrenting can get the whole node nuked.
		//   - SMTP (port 25): outbound mail abuse / spam, providers
		//     blacklist the IP within hours.
		torrentRule,
		map[string]any{
			"type":        "field",
			"port":        "25",
			"outboundTag": "blocked",
		},
	}...)

	// The cascade fragments are two widths of rule in one list, and the policy
	// goes between them. See cutCascadeRulesAtTheFirstDoor: the narrow ones (the
	// A4 grants, the QUIC block) stay above, the doors below.
	var narrowCascadeRules, cascadeDoors []json.RawMessage
	if cascade != nil {
		narrowCascadeRules, cascadeDoors = cutCascadeRulesAtTheFirstDoor(cascade.RoutingRules)
	}
	for _, r := range narrowCascadeRules {
		rules = append(rules, r)
	}

	// The operator's policy sits between the things it must not disturb: after
	// Protection above (DNS hijack, BitTorrent, SMTP - ours, and a policy rule
	// must not be able to unblock what we block) and after any narrow cascade
	// rule (a grant sold to one subscriber outranks a preference set for
	// everybody), and before the doors out below, so "RU direct, the rest
	// through the tunnel" actually beats a cascade entry's catch-all. Put after
	// the doors instead and the catch-all matches first and the policy never
	// fires, which is the exact shape of the WARP bug noted below.
	//
	// Nil or empty appends nothing, so a node without a policy renders
	// byte-identically to before this existed.
	kept, dropped := fitCascadeExits(policy, cascade)
	logDroppedCascadeRules(dropped)
	if report != nil {
		if dropped == nil {
			dropped = []dto.PolicyNotDrawn{}
		}
		*report = &dto.PolicyDrawn{Drawing: cascadeDrawingOf(cascade), NotDrawn: dropped}
	}
	policyRules, err := buildPolicyRules(kept)
	if err != nil {
		return nil, err
	}
	// Only VLESS carries route values. SOCKS-only configurations may
	// include dormant copies of legacy cascade rules.
	for _, in := range inboundCfgs {
		if userInboundProtocol(in) != "vless" {
			continue
		}
		policyRules, cascadeDoors, err = gateEntryPolicy(policyRules, narrowCascadeRules, cascadeDoors, drawnOutboundTags(cascade))
		if err != nil {
			return nil, err
		}
		break
	}
	rules = append(rules, policyRules...)
	rules = append(rules, source.routes...)

	// C3: append cascade fragments. Order matters: cascade rules come AFTER the
	// base block/dns rules so a cascade entry's catch-all (user traffic ->
	// link-out) doesn't shadow DNS-hijack/BitTorrent/SMTP handling.
	if cascade != nil {
		for _, ib := range cascade.Inbounds {
			inbounds = append(inbounds, ib)
		}
		for _, ob := range cascade.Outbounds {
			outbounds = append(outbounds, ob)
		}
		for _, r := range cascadeDoors {
			rules = append(rules, r)
		}
	}

	// WARP egress: the Cloudflare WARP wireguard outbound, and each inbound
	// that carries WARP routed through it. Appended last so the DNS,
	// BitTorrent/SMTP block, and cascade rules still take precedence (warp +
	// cascade is out of v1 scope: cascade routing matches first, so the warp
	// rule simply never fires on a cascade node).
	//
	// A-033, 22.10: this read `cfg`, the LAST inbound of the loop above, so on
	// a node with two xray inbounds the WARP of the first was not rendered at
	// all and its users went out directly while the panel showed WARP on. Each
	// inbound is now asked for its own. The first credentials keep the tag
	// "warp" (the policy action routes there); an inbound with other
	// credentials gets an outbound of its own.
	warpTags := map[string]string{} // rendered outbound JSON -> its tag
	for _, ib := range inboundCfgs {
		c := ib.withDefaults()
		if c.Warp == nil {
			continue
		}
		ob := buildWarpOutbound(c.Warp)
		key, _ := json.Marshal(ob)
		tag, seen := warpTags[string(key)]
		if !seen {
			tag = "warp"
			if len(warpTags) > 0 {
				tag = "warp-" + c.Tag
			}
			warpTags[string(key)] = tag
			ob["tag"] = tag
			outbounds = append(outbounds, ob)
		}
		rules = append(rules, map[string]any{
			"type":        "field",
			"inboundTag":  []string{c.Tag},
			"outboundTag": tag,
		})
	}

	// C3-auto: a latency-balanced entry ships `routing.balancers` (its user rule
	// targets one via balancerTag) plus a top-level `observatory` probing the
	// link-out outbounds. Both are raw JSON the panel owns; nil/empty = no
	// balancer, so the output stays byte-identical to a plain / non-cascade node.
	routing := map[string]any{
		"domainStrategy": "IPIfNonMatch",
		"rules":          rules,
	}
	if cascade != nil && len(cascade.Balancers) > 0 {
		bals := make([]any, 0, len(cascade.Balancers))
		for _, b := range cascade.Balancers {
			bals = append(bals, b)
		}
		routing["balancers"] = bals
	}

	// Э3 piece F: who answers the users' name lookups. One section for the whole
	// process, and one setting for the whole node to match.
	dnsSection := renderDnsSection(dns)

	doc := map[string]any{
		// ⚠ xray keeps TWO logs, and `loglevel` governs only one of them.
		//
		//   - The error log: `loglevel` `warning`, not `info`. A refused config,
		//     a failed start and a dead leg all print at warning or above.
		//   - The ACCESS log: a line per connection with the client's IP, the
		//     destination and the user's email. `loglevel` does not touch it; an
		//     empty `access` sends it to stdout, which is journald (xray-core
		//     v26.3.27 infra/conf/log.go, LogConfig.Build: "none" disables, ""
		//     keeps the console). So `access: none`, always.
		//   - The DNS log: off unless `dnsLog` is true; said so here too.
		//
		// Two reasons, both found in the field. Disk: journald mirrors into
		// syslog, which our installer does not cap (3 GB on an operator's exit
		// node, PR #43, 2026-08-17). And privacy: who connected from where to
		// what, kept on the box for anyone who reads the journal (aeza-de-01,
		// 26.10, with loglevel already at warning). Until then this comment
		// promised that warning alone kept the per-connection lines out; it did
		// not.
		"log": map[string]any{
			"loglevel": "warning",
			"access":   "none",
			"dnsLog":   false,
		},
		"stats": map[string]any{},
		"api": map[string]any{
			"tag": "api",
			// RoutingService for `xray api adrules`: a routing-only change is
			// handed to the running core instead of restarting it (A-134).
			// Without it the call answers "unknown service
			// xray.app.router.command.RoutingService" (found on the live test,
			// 22.10).
			"services": []string{"StatsService", "HandlerService", "RoutingService"},
		},
		"policy": map[string]any{
			"levels": map[string]any{
				"0": map[string]any{
					"statsUserUplink":   true,
					"statsUserDownlink": true,
					// A-218: open connections counted per email, for
					// statsgetallonlineusers. rmu takes a user off an inbound
					// and leaves their open connections running; this is how
					// the panel sees them.
					"statsUserOnline": true,
				},
			},
			"system": map[string]any{
				"statsInboundUplink":   true,
				"statsInboundDownlink": true,
			},
		},
		"inbounds":  inbounds,
		"outbounds": outbounds,
		"routing":   routing,
	}
	// The resolver the panel named, else the default one (E37): no longer the
	// host's resolver alone, which took every host of the core down with it.
	if dnsSection == nil {
		dnsSection = defaultDnsSection(ipv6)
	}
	doc["dns"] = dnsSection
	// A balanced entry also carries the top-level `observatory` (nil on every
	// other node, so the key is simply absent there).
	if cascade != nil && len(cascade.Observatory) > 0 {
		doc["observatory"] = cascade.Observatory
	}
	blob, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := validateXHTTPSockopt(blob); err != nil {
		return nil, err
	}
	return blob, nil
}

// userInboundEntry is one user-facing inbound as the full config carries it.
// The live replacement of a socks/http inbound (`api adi`) sends exactly this
// object, so the running core and the file on disk cannot disagree about it.
// cfg must already carry its defaults.
func userInboundEntry(cfg InboundConfig, users []xrayClient) map[string]any {
	return map[string]any{
		"tag":            cfg.Tag,
		"listen":         cfg.ListenHost,
		"port":           cfg.ListenPort,
		"protocol":       userInboundProtocol(cfg),
		"settings":       buildUserInboundSettings(cfg, users),
		"streamSettings": buildStreamSettings(cfg),
		// Sniffing: slice 24c part 2. Lets routing rules see the
		// real destination protocol/SNI rather than just the IP/port,
		// which is needed for the `geosite:` and `protocol:` matchers
		// below to actually fire. `routeOnly: false` (default) means
		// the sniffed value also drives the connection, so DNS-over-
		// HTTPS hijack-protection rules work too.
		"sniffing": map[string]any{
			"enabled":      true,
			"destOverride": []string{"http", "tls", "quic"},
		},
	}
}

// userInboundProtocol picks the Xray-core inbound protocol for the user-
// facing endpoint based on the configured subprotocol. Both protocols share
// the REALITY streamSettings stack and the api/stats infrastructure, only
// the inbound `protocol` and the `clients` element shape differ.
func userInboundProtocol(cfg InboundConfig) string {
	switch cfg.Subprotocol {
	case "trojan":
		return "trojan"
	case "vmess":
		return "vmess"
	case subprotocolSocks:
		return "socks"
	case subprotocolHTTP:
		return "http"
	default:
		return "vless"
	}
}

// plainInboundSettings is the settings block of a socks or http inbound: one
// account per user, login = username, password = xrayUuid.
//
// Both defaults that matter are written out, not left to xray:
//   - socks `auth: "password"`: without it xray builds a NO_AUTH server
//     (infra/conf/socks.go:40-48, the default branch), an open proxy;
//   - socks `udp: false` and http `allowTransparent: false`: xray's zero values
//     already, pinned here so a default changing upstream cannot open them.
func plainInboundSettings(cfg InboundConfig, users []xrayClient) map[string]any {
	accounts := make([]map[string]any, 0, len(users))
	for _, u := range plainAccounts(users) {
		accounts = append(accounts, map[string]any{"user": u.Login, "pass": u.ID})
	}
	if cfg.Subprotocol == subprotocolSocks {
		return map[string]any{
			"auth":     "password",
			"accounts": accounts,
			"udp":      false,
		}
	}
	return map[string]any{
		"accounts":         accounts,
		"allowTransparent": false,
	}
}

// buildUserInboundSettings produces the inbound's `settings` block. VLESS
// expects `{clients: [{id, email, flow}], decryption: "none"}`; Trojan
// expects `{clients: [{password, email}]}` (Trojan defines no flow and no
// payload encryption beyond TLS). Slice 24c part 3.
//
// We reuse `xrayClient.ID` as the Trojan password, UUIDs have plenty of
// entropy and the user already has one (`user.xrayUuid`) tracked by the
// panel, so we don't grow the credential surface.
func buildUserInboundSettings(cfg InboundConfig, users []xrayClient) map[string]any {
	if cfg.isPlain() {
		return plainInboundSettings(cfg, users)
	}
	if cfg.Subprotocol == "trojan" {
		clients := make([]map[string]any, 0, len(users))
		for _, u := range users {
			clients = append(clients, map[string]any{
				"password": u.ID,
				"email":    u.Email,
			})
		}
		return map[string]any{
			"clients": clients,
		}
	}
	if cfg.Subprotocol == "vmess" {
		// VMess: per-user UUID, AEAD (alterId omitted = 0). No Vision flow and
		// no `decryption` field (VMess negotiates its own cipher via `scy` on
		// the client side).
		clients := make([]map[string]any, 0, len(users))
		for _, u := range users {
			clients = append(clients, map[string]any{
				"id":    u.ID,
				"email": u.Email,
			})
		}
		return map[string]any{
			"clients": clients,
		}
	}
	// VLESS: default. `flow` comes from THIS inbound, so the same user is served
	// with Vision where the transport allows it (raw) and without it where xray
	// would reject the mismatch (xhttp/ws/grpc/kcp/httpupgrade). Empty stays
	// omitted, which is the canonical "no Vision" shape.
	clients := make([]map[string]any, 0, len(users))
	for _, u := range users {
		c := map[string]any{
			"id":    u.ID,
			"email": u.Email,
		}
		if cfg.Flow != "" {
			c["flow"] = cfg.Flow
		}
		clients = append(clients, c)
	}
	return map[string]any{
		"clients":    clients,
		"decryption": "none",
	}
}

// splitPEMLines turns a PEM blob into the line array xray's tlsSettings
// `certificate`/`key` fields expect. Trims surrounding whitespace and
// normalises CRLF so a pasted cert renders cleanly.
func splitPEMLines(pem string) []string {
	clean := strings.ReplaceAll(strings.TrimSpace(pem), "\r\n", "\n")
	return strings.Split(clean, "\n")
}

// buildStreamSettings selects the right Xray streamSettings shape for the
// configured network transport. REALITY+Vision canonical is `raw`; other
// transports are slice 24c part 2 additions.
func buildStreamSettings(cfg InboundConfig) map[string]any {
	network := cfg.Network
	if network == "" {
		network = "raw"
	}
	path := cfg.Path
	if path == "" {
		path = "/"
	}

	security := "reality"
	switch cfg.Security {
	case "none":
		security = "none"
	case "tls":
		security = "tls"
	}
	stream := map[string]any{
		"network":  network,
		"security": security,
	}
	// REALITY material is emitted only for the reality security layer; "none"
	// is a plain transport (the TLS, if any, is terminated by a fronting CDN).
	if security == "reality" {
		realitySettings := map[string]any{
			"show":        false,
			"dest":        cfg.RealityDest,
			"xver":        cfg.RealityXver,
			"serverNames": cfg.RealityServerNames,
			"privateKey":  cfg.RealityPrivateKey,
			"shortIds":    cfg.RealityShortIDs,
		}
		// B3: only emit maxTimeDiff when set, so the default (0) render stays
		// byte-identical to pre-B3 configs.
		if cfg.RealityMaxTimeDiff > 0 {
			realitySettings["maxTimeDiff"] = cfg.RealityMaxTimeDiff
		}
		// G: throttle unverified fallback (probe) connections. Emitted only when
		// set, so the default (0) render stays byte-identical to pre-G configs.
		if cfg.RealityLimitFallbackUploadBytesPerSec > 0 {
			realitySettings["limitFallbackUpload"] = map[string]any{
				"afterBytes":       0,
				"bytesPerSec":      cfg.RealityLimitFallbackUploadBytesPerSec,
				"burstBytesPerSec": cfg.RealityLimitFallbackUploadBytesPerSec,
			}
		}
		if cfg.RealityLimitFallbackDownloadBytesPerSec > 0 {
			realitySettings["limitFallbackDownload"] = map[string]any{
				"afterBytes":       0,
				"bytesPerSec":      cfg.RealityLimitFallbackDownloadBytesPerSec,
				"burstBytesPerSec": cfg.RealityLimitFallbackDownloadBytesPerSec,
			}
		}
		stream["realitySettings"] = realitySettings
	}
	// TLS terminates on the node with the operator-supplied cert, embedded
	// inline (no ACME). xray accepts `certificate`/`key` as string arrays.
	if security == "tls" {
		tls := map[string]any{
			"certificates": []map[string]any{
				{
					"certificate": splitPEMLines(cfg.TLSCert),
					"key":         splitPEMLines(cfg.TLSKey),
				},
			},
		}
		if cfg.TLSServerName != "" {
			tls["serverName"] = cfg.TLSServerName
		}
		// B3: harden against SNI probing. Off by default; omitting the field
		// keeps pre-B3 configs byte-identical.
		if cfg.TLSRejectUnknownSni {
			tls["rejectUnknownSni"] = true
		}
		stream["tlsSettings"] = tls
	}
	// XHTTP defaults have already been applied by withDefaults.
	if sockopt := buildInboundSockopt(cfg); sockopt != nil {
		stream["sockopt"] = sockopt
	}

	switch network {
	case "raw", "":
		// nothing extra, REALITY+Vision canonical
	case "ws":
		ws := map[string]any{"path": path}
		if cfg.HostHeader != "" {
			ws["headers"] = map[string]any{"Host": cfg.HostHeader}
		}
		stream["wsSettings"] = ws
	case "xhttp":
		// B3: mode from the panel; empty falls back to "auto" so pre-B3 configs
		// render identically.
		mode := cfg.XhttpMode
		if mode == "" {
			mode = "auto"
		}
		xh := map[string]any{"path": path, "mode": mode}
		if cfg.HostHeader != "" {
			xh["host"] = cfg.HostHeader
		}
		// B3: request padding blurs the packet-size signature under DPI. Empty
		// (default) omits `extra`, keeping the render byte-stable.
		if cfg.XhttpPaddingBytes != "" {
			xh["extra"] = map[string]any{"xPaddingBytes": cfg.XhttpPaddingBytes}
		}
		stream["xhttpSettings"] = xh
	case "httpupgrade":
		hu := map[string]any{"path": path}
		if cfg.HostHeader != "" {
			hu["host"] = cfg.HostHeader
		}
		stream["httpupgradeSettings"] = hu
	case "grpc":
		stream["grpcSettings"] = map[string]any{
			"serviceName": cfg.ServiceName,
			// B3: multiMode from the panel; default false matches pre-B3 render.
			"multiMode": cfg.GrpcMultiMode,
		}
	case "kcp":
		// mKCP is UDP-based; collides with Hysteria on the same UDP port,
		// the panel-side schema validation should reject overlap when
		// creating an inbound on a node that already has a Hysteria inbound
		// using the same port. We don't enforce that here (one node →
		// possibly multiple adapters → cross-adapter awareness lives on
		// the panel side).
		stream["kcpSettings"] = map[string]any{
			"mtu":              1350,
			"tti":              50,
			"uplinkCapacity":   100,
			"downlinkCapacity": 100,
			"congestion":       false,
			"readBufferSize":   2,
			"writeBufferSize":  2,
			// Xray 26 rejects the obsolete header field even for type "none".
		}
	}
	return stream
}

// buildInboundSockopt is the inbound's streamSettings.sockopt, or nil when none
// of its values is set. Only a positive value is drawn: 0 means "as the core
// does", and a negative keepalive means something else to xray (keepalive off),
// which the panel does not offer and this does not pass on.
func buildInboundSockopt(cfg InboundConfig) map[string]any {
	sockopt := map[string]any{}
	if cfg.TCPUserTimeout > 0 {
		sockopt["tcpUserTimeout"] = cfg.TCPUserTimeout
	}
	if cfg.TCPKeepAliveIdle > 0 {
		sockopt["tcpKeepAliveIdle"] = cfg.TCPKeepAliveIdle
	}
	if cfg.TCPKeepAliveInterval > 0 {
		sockopt["tcpKeepAliveInterval"] = cfg.TCPKeepAliveInterval
	}
	if len(sockopt) == 0 {
		return nil
	}
	return sockopt
}

// buildWarpOutbound renders the Cloudflare WARP wireguard outbound (tag "warp").
// PublicKey/Endpoint/MTU fall back to Cloudflare's well-known defaults; reserved
// (the account client_id, 3 bytes) is emitted only when present - required in
// some regions, harmless elsewhere. Per docs/studies/STUDY-warp-native.md.
func buildWarpOutbound(w *WarpConfig) map[string]any {
	pub := w.PublicKey
	if pub == "" {
		pub = warpDefaultPublicKey
	}
	endpoint := w.Endpoint
	if endpoint == "" {
		endpoint = warpDefaultEndpoint
	}
	mtu := w.MTU
	if mtu == 0 {
		mtu = warpDefaultMTU
	}
	settings := map[string]any{
		"secretKey": w.SecretKey,
		"address":   w.Address,
		"peers": []map[string]any{{
			"publicKey":  pub,
			"allowedIPs": []string{"0.0.0.0/0", "::/0"},
			"endpoint":   endpoint,
		}},
		"mtu": mtu,
	}
	if len(w.Reserved) == 3 {
		settings["reserved"] = w.Reserved
	}
	return map[string]any{
		"protocol": "wireguard",
		"tag":      "warp",
		"settings": settings,
	}
}

// validateConfig asks the core itself whether it would load this config, by
// running `xray -test -c` against a copy in a temp dir.
//
// Why the core and not our own checks: xray answers a rejected config by
// refusing ALL of it, not the offending part. One bad field takes down the
// user inbounds too, so a node that was serving fine goes dark. Nothing we can
// assert about the JSON ourselves is the same question as "will it start", and
// on 2026-08-15 that difference cost a live cascade both of its entries for
// hours: the panel sent a balancer with no observatory, the agent wrote it over
// the working config, and the core then crash-looped until its restart budget
// ran out.
//
// The check runs against the operator's own binary, which is the point. The
// panel validates its fragments in CI, but with OUR pinned xray; the node may
// run a different build, and it is the node's core that has to accept it.
//
// WHAT IT DOES NOT CATCH, verified against the pinned v26.3.27 on 2026-09-21:
// `-test` catches invalid VALUES, not unknown FIELDS. A `realityNoSuchField`
// added to a working REALITY inbound answers "Configuration OK." and exit 0,
// so a field we mistype, or one upstream renames, produces no refusal at all
// and the inbound quietly runs as something other than what the panel shows.
// Until the rendered config is checked against the core's own schema, the only
// wall against that is the golden tests in this package.
//
// An empty binary path (config-only mode) skips the check: there is nothing to
// ask, and nothing will be started either.
func validateConfig(ctx context.Context, run RunCmdFunc, binary string, blob []byte) error {
	if binary == "" || run == nil {
		return nil
	}
	dir, err := os.MkdirTemp("", "iceslab-xray-test-")
	if err != nil {
		return fmt.Errorf("temp dir for config test: %w", err)
	}
	defer os.RemoveAll(dir)
	candidate := filepath.Join(dir, "config.json")
	if err := os.WriteFile(candidate, blob, 0o600); err != nil {
		return fmt.Errorf("write candidate config: %w", err)
	}
	out, err := run(ctx, binary, "-test", "-c", candidate)
	if err != nil {
		// The core's own words, trimmed: they name the offending part, and this
		// message is what an operator will read in the agent's journal.
		return fmt.Errorf("core rejected the config: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// writeConfig atomically writes the config to disk via the shared
// atomicfile helper (fsync(file)+fsync(dir)). xray never sees a
// half-written config even if Restart races the writer or the box
// power-cycles right after the rename.
func writeConfig(path string, blob []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", dir, err)
	}
	return atomicfile.Write(path, blob, 0o600)
}
