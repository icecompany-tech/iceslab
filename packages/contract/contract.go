// Package contract is the panel-to-agent wire format of a push: the request the
// panel's render builds and the roster it sends after it.
//
// ⚠ A THIRD copy of the contract until the agent takes it:
// packages/shared/src/transport.ts and apps/node/internal/dto/dto.go hold the same
// shape. Every type here is dto.go's, field for field, json tag for json tag, and a
// change to either of those two changes this file in the same commit (ARCH 10.11).
// The guard is apps/panel/internal/workspace_test.go until the agent's own (BACK)
// replaces it. Behaviour stays in the agent: no methods here.
//
// A module that imports this package requires it with a replace in its own go.mod,
// as apps/panel does (require v0.0.0, replace ../../packages/contract): a build
// outside the workspace (GOWORK=off, a release of the agent) sees no go.work.
package contract

import "encoding/json"

// ProtocolName mirrors the union in shared/transport.ts.
type ProtocolName string

const (
	ProtocolHysteria    ProtocolName = "hysteria"
	ProtocolXray        ProtocolName = "xray"
	ProtocolAmneziaWG   ProtocolName = "amneziawg"
	ProtocolNaive       ProtocolName = "naive"
	ProtocolShadowsocks ProtocolName = "shadowsocks"
	ProtocolTuic        ProtocolName = "tuic"
	ProtocolAnytls      ProtocolName = "anytls"
	ProtocolShadowtls   ProtocolName = "shadowtls"
)

// EngineName identifies the proxy core that renders an inbound. Most protocols
// have a single native core; the shared protocols can additionally be served
// by the sing-box engine (engine-choice).
type EngineName string

const (
	EngineXray     EngineName = "xray"
	EngineHysteria EngineName = "hysteria"
	EngineSingbox  EngineName = "singbox"
	// AmneziaWG as a chain entry, phase 7. Its adapter answers Engine() with
	// the same word.
	EngineAmneziawg EngineName = "amneziawg"
)

type ProtocolCredentials struct {
	HysteriaPassword   string `json:"hysteriaPassword,omitempty"`
	XrayUUID           string `json:"xrayUuid,omitempty"`
	NaivePassword      string `json:"naivePassword,omitempty"`
	AmneziaWGPublicKey string `json:"amneziawgPublicKey,omitempty"`
	// AmneziaWGAllowedIP is the IP the panel allocated for this user inside
	// the inbound's subnet (e.g. "10.0.0.42"). The adapter writes it into
	// the peer block as `<ip>/32`. Only present when the user has access to
	// an amneziawg inbound.
	AmneziaWGAllowedIP string `json:"amneziawgAllowedIp,omitempty"`
	// AmneziaWGAllowedIP3 is the user's address on the node's 3.1 interface
	// (t07-6), from the 3.1 profile's own subnet: the two interfaces cannot
	// share one. Same public key.
	AmneziaWGAllowedIP3 string `json:"amneziawgAllowedIp3,omitempty"`
	// TUIC (sing-box engine): per-user UUID + password. Both required for a
	// TUIC v5 client to authenticate. Only present when the user has access
	// to a tuic inbound.
	TuicUUID     string `json:"tuicUuid,omitempty"`
	TuicPassword string `json:"tuicPassword,omitempty"`
	// AnyTLS (sing-box engine): per-user password (password-only auth).
	AnytlsPassword string `json:"anytlsPassword,omitempty"`
	// ShadowTLS (sing-box engine): per-user password for the shadowtls v3
	// users[] (the inner shadowsocks key is server-wide, in the inbound config).
	ShadowtlsPassword string `json:"shadowtlsPassword,omitempty"`
}

// ───── POST /addUser ─────

type AddUserRequest struct {
	UserID      string              `json:"userId"`
	ShortID     string              `json:"shortId"`
	Username    string              `json:"username"`
	Credentials ProtocolCredentials `json:"credentials"`
	// InboundIDs (A-022): the inbounds of THIS node (InboundDto.ID, the panel's
	// binding id) the user is served on. SET semantics: exactly these, and the
	// user is taken off every other inbound of the node; an empty list equals
	// removeUser here. nil (absent) = every inbound, the behaviour before the
	// field and what an older panel sends. A pointer, since a plain slice
	// cannot tell absent from empty.
	InboundIDs *[]string `json:"inboundIds,omitempty"`
}

// ───── POST /addUsers ─────
//
// A-112: the roster after a push, many users per request instead of one
// /addUser each. Every entry goes through exactly what /addUser does, in
// order, and one entry's failure does not stop the rest.

type AddUsersRequest struct {
	Users []AddUserRequest `json:"users"`
}

// ───── POST /applyInbounds ─────
//
// Panel pushes the FULL set of enabled inbounds bound to this node. Slice 24:
// replaces the env-var workflow (XRAY_REALITY_*, /etc/hysteria/config.yaml
// hand-edits) caught as friction during the 2026-05-06 VPS test.
//
// The Config field is intentionally raw JSON: each adapter decodes only the
// shape that matches its protocol. Keeps the dto layer protocol-agnostic and
// avoids forcing every node-agent build to know every protocol's schema.

type InboundDto struct {
	ID       string       `json:"id"`
	Name     string       `json:"name"`
	Protocol ProtocolName `json:"protocol"`
	// Engine pins the proxy core that renders this inbound. Empty -> the
	// protocol's NativeEngine. Lets a shared protocol (vless/vmess/trojan/ss/
	// hy2) be served by the sing-box engine instead of its native core.
	Engine EngineName      `json:"engine,omitempty"`
	Port   int             `json:"port"`
	Config json.RawMessage `json:"config"`
}

// NodePolicy mirrors NodePolicy in shared/transport.ts: what this node does
// with traffic, decided by the node rather than by the client.
//
// A stage of its own, alongside the inbounds rather than inside one. The
// cascade fragments it resembles hang off an InboundDto and are absent on a
// plain node, they are several lists merged in a loop with nobody owning the
// order between them (the WARP rule in xray/config.go already loses that race),
// and being raw xray objects they cannot be named, which a non-xray core needs:
// on AmneziaWG the same policy is iptables in PostUp.
//
// Nil or an empty rule list must render exactly as before. That is the property
// the first commit is verified against.
type NodePolicy struct {
	// Evaluated top to bottom, first match wins.
	Rules []NodePolicyRule `json:"rules"`
}

type NodePolicyRule struct {
	Match  NodePolicyMatch  `json:"match"`
	Action NodePolicyAction `json:"action"`
}

// NodePolicyMatch: every field optional, they AND together. Empty = catch-all,
// which is legitimate as the last rule and a mistake anywhere else.
//
// Domain and IP carry the engine-neutral spelling the panel uses elsewhere
// ("geosite:category-ru", "geoip:ru", "domain:example.com", plain hosts, CIDRs);
// the node translates for whatever core it runs.
type NodePolicyMatch struct {
	Domain   []string `json:"domain,omitempty"`
	IP       []string `json:"ip,omitempty"`
	Port     string   `json:"port,omitempty"`
	Protocol []string `json:"protocol,omitempty"`
	Network  string   `json:"network,omitempty"`
}

// Action kinds. A destination, not a direction.
const (
	PolicyActionDirect  = "direct"
	PolicyActionBlock   = "block"
	PolicyActionWarp    = "warp"
	PolicyActionCascade = "cascade"
	// Internal denial for a known audience when its requested route
	// cannot be drawn. Older cores must refuse this unknown action.
	PolicyActionBlockUsers = "block-users"
)

// NodePolicyAction is the TypeScript discriminated union flattened: `kind`
// selects, and `exit` belongs to the cascade kind alone. Go has no union type,
// so an unknown kind has to be rejected explicitly by the renderer rather than
// falling through to a default - a policy rule that quietly does something else
// is worse than one that refuses to apply.
type NodePolicyAction struct {
	Kind string `json:"kind"`
	// Cascade only: the outbound name the PANEL generated in this node's
	// cascade fragments. Opaque here; a name that is not in the rendered config
	// fails the core's own validation, which is louder than a rule that never
	// fires.
	Exit string `json:"exit,omitempty"`
	// Block-users requires a nonempty list of canonical user IDs and no exit.
	// Cascade (A-277): at an xray entry, the users the door of that
	// direction lets through, by the panel's entry gate; drawn as the rule's
	// `user`. Absent: everybody, as before. Never drawn empty: an empty `user`
	// in xray matches everyone, so such a rule is left out (NotDrawn).
	Users []string `json:"users,omitempty"`
}

// DnsCfg mirrors DnsCfg in shared/transport.ts: who answers the name lookups of
// this NODE's users (Э3 piece F).
//
// The node renders no `dns` section today, so the DNS-hijack rule hands client
// queries to dns-out and they fall through to the NODE's system resolver. On a
// cascade that is the wrong machine: the name is resolved by the entry while
// the connection leaves from the exit (E13). Naming a resolver fixes it without
// touching the routing stages, because the built-in DNS dials its servers as
// ordinary connections and those take the same road as the traffic.
//
// On the node rather than on a profile: the core keeps ONE dns section per
// process and the process is one per node, so a per-profile setting meant two
// profiles on one node could disagree about a value only one of them could get.
//
// Nil renders exactly as before, which is the property the first commit is
// verified against.
type DnsCfg struct {
	// Servers in order; the first whose Domains match answers. A bare address
	// with no Domains is the general resolver.
	Servers []DnsServer `json:"servers"`
	// UseIP | UseIPv4 | UseIPv6. Empty = the core's default.
	QueryStrategy string `json:"queryStrategy,omitempty"`
	DisableCache  bool   `json:"disableCache,omitempty"`
}

type DnsServer struct {
	// Plain IP or a DoH endpoint. A plain IP dodges the bootstrap problem of
	// resolving the resolver's own hostname.
	Address string `json:"address"`
	// Names this server is authoritative for. Empty = it answers everything,
	// and it renders as a bare string rather than an object, which is the shape
	// xray uses for a plain fallback resolver.
	Domains []string `json:"domains,omitempty"`
	// Only accept answers inside these ranges, e.g. ["geoip:ru"].
	ExpectIPs []string `json:"expectIps,omitempty"`
	// Keep queries this server declined off the general resolver.
	SkipFallback bool `json:"skipFallback,omitempty"`
}

type ApplyInboundsRequest struct {
	Inbounds []InboundDto `json:"inbounds"`
	// Raw rather than decoded: the server hands it to whichever adapters accept
	// a policy without interpreting it, exactly as it does with InboundDto.
	// Config. Absent field = nil = render as before.
	Policy json.RawMessage `json:"policy,omitempty"`
	// The node's resolver (DnsCfg), raw for the same reason as Policy. Absent
	// field = nil = no `dns` section, the host's own resolver answers.
	Dns json.RawMessage `json:"dns,omitempty"`
	// This node's hop in a cascade. Absent = not part of one.
	Cascade *NodeCascade `json:"cascade,omitempty"`
	// The chain as its own process (phase 4). Absent = this node draws the
	// chain inside its user core, which is what every node does today.
	//
	// ⚠ For one transitional release the panel sends BOTH this and Cascade. An
	// agent that understands Chain must IGNORE Cascade: two link-outs for one
	// chain would fight over the link port. An older agent never sees this
	// field and keeps reading Cascade, so a half-updated fleet keeps serving.
	Chain *NodeChain `json:"chain,omitempty"`
	// The geo files this push stands on (phase 9), each already laid out in
	// the geo directory through PUT /assets. Absent = the directory is not
	// touched, the state of every push from an older panel. A named file this
	// agent does not hold with that sha256 refuses the WHOLE push before
	// anything is applied: 409 GEO_MISSING.
	Geo *NodeGeo `json:"geo,omitempty"`
}

// NodeGeo mirrors NodeGeo in shared/transport.ts. Contract:
// docs/plan/geo-contract.md section 1.
type NodeGeo struct {
	// A label for the set of files; comparison is by each file's sha256.
	Version string        `json:"version"`
	Files   []NodeGeoFile `json:"files"`
}

// NodeGeoFile is one file in the geo directory.
type NodeGeoFile struct {
	// Name matches geo.ValidName: geosite.dat, geoip.dat, iceslab-<set>.dat
	// or iceslab-<set>.<tag>.json.
	Name   string `json:"name"`
	Sha256 string `json:"sha256"`
	Size   int64  `json:"size"`
	// Reader is who reads it: "xray" (a .dat, so a change restarts xray) or
	// "chain" (a rule-set the chain reloads by itself).
	Reader string `json:"reader"`
}

// NodeChain mirrors NodeChain in shared/transport.ts: the chain drawn by a
// separate process, rendered by the PANEL.
//
// Config is raw for the same reason Fragments is: there is one renderer and one
// chain engine, so a second vocabulary in the middle would buy nothing and go
// stale against the engine's own schema. The agent asks the engine whether it
// loads (`sing-box check`), writes it, starts it.
type NodeChain struct {
	// Which engine runs the chain. Checked rather than assumed: an agent that
	// does not know the name must refuse the block, not guess at the JSON.
	Engine string `json:"engine"`
	// The engine's own config, verbatim.
	Config json.RawMessage `json:"config"`
	// One loopback socks listener per WAY OUT, not per node: a pool of exits on
	// a direction shares one, the same way it shares one link port.
	Socks []ChainSocks `json:"socks"`
	// Password for every listener above. On 127.0.0.1 and still authenticated:
	// a VPS has other users, and an unauthenticated proxy on loopback is an
	// open relay for anyone with a shell on that machine.
	SocksPassword string `json:"socksPassword"`
	// What the USER'S core renders while the chain process holds the chain: the
	// same cascade fragments, ending in a socks outbound to the loopback ports
	// above instead of a leg dialled across the internet.
	//
	// ⚠ HERE and not in Cascade, because both blocks go out together for one
	// release. Cascade is what an OLD agent applies, so it must stay the legacy
	// drawing or that agent would point its xray at a socks port nothing is
	// listening on. A new agent therefore ignores Cascade and renders this.
	//
	// Absent on a transit or an exit: they have no user core to hand over from.
	UserCore *ChainUserCore `json:"userCore,omitempty"`
	// Tunnels are the AWG tunnels this node's legs ride in, phase 8, on both
	// ends of each leg. Mirrors NodeChain.tunnels. Shipped in the contract ahead
	// of the agent's half (Ф8.2); until then no panel sends it.
	Tunnels []ChainTunnel `json:"tunnels,omitempty"`
	// GRETunnels contains prepared IPv4 GRE link ends, separate from AWG.
	GRETunnels []ChainGRETunnel `json:"greTunnels,omitempty"`
	// LinkIngress (A-111) is every port the chain receives legs on over the
	// internet, with the previous hops that dial it. Mirrors
	// NodeChain.linkIngress: the agent opens these in the firewall on every
	// push and at start from the stored push.
	LinkIngress []ChainLinkIngress `json:"linkIngress,omitempty"`
}

// ChainGRETunnel is the material for this node's end of a GRE link.
type ChainGRETunnel struct {
	LinkID         string `json:"linkId"`
	Revision       string `json:"revision"`
	Iface          string `json:"iface"`
	LocalOuter     string `json:"localOuter"`
	RemoteOuter    string `json:"remoteOuter"`
	LocalInnerCIDR string `json:"localInnerCidr"`
	RemoteInner    string `json:"remoteInner"`
	MTU            int    `json:"mtu"`
}

// ChainLinkIngress mirrors ChainLinkIngress in shared/transport.ts.
type ChainLinkIngress struct {
	Port int `json:"port"`
	// Transports is tcp, udp, or both.
	Transports []string `json:"transports"`
	// AllowFrom is the previous hops' addresses; never empty from the panel.
	AllowFrom []string `json:"allowFrom"`
}

// ChainTunnelIfacePrefix starts the name of every leg tunnel: awg-l<index>.
// The agent refuses a tunnel named otherwise, so a panel cannot point it at an
// interface that belongs to something else on the machine. Mirrors
// LINK_TUNNEL_IFACE_PREFIX in shared/transport.ts (contract-mirror.test.ts).
const ChainTunnelIfacePrefix = "awg-l"

// ChainTunnel mirrors ChainTunnel in shared/transport.ts: one AWG tunnel under
// a cascade leg, as its end on this node sees it.
type ChainTunnel struct {
	// Iface is awg-l<index>.
	Iface string `json:"iface"`
	// Conf is the whole awg-quick config for this end, verbatim.
	Conf string `json:"conf"`
	// ListenPort is set on the receiving end only: the UDP port to open.
	ListenPort int `json:"listenPort,omitempty"`
}

// ChainUserCore mirrors NodeChain.userCore in shared/transport.ts, which is a
// union by engine: xray carries Fragments, hysteria carries Socks (phase 6),
// amneziawg carries TProxy (phase 7).
//
// Go has no sum types, so the union is optional halves here and the rule is
// enforced by Payload: the half that belongs to the named engine must be there,
// and no other one may be. The adapter the payload is handed to never has to
// guess which half it was given.
type ChainUserCore struct {
	Engine    EngineName           `json:"engine"`
	Fragments json.RawMessage      `json:"fragments,omitempty"`
	Socks     *ChainUserCoreSocks  `json:"socks,omitempty"`
	TProxy    *ChainUserCoreTProxy `json:"tproxy,omitempty"`
	// TProxy3 is the 3.1 interface's hand-off (t07-6b), its own mark.
	TProxy3 *ChainUserCoreTProxy `json:"tproxy3,omitempty"`
}

// ChainUserCoreTProxy mirrors ChainUserCoreTProxy in shared/transport.ts: where
// an awg interface steers its users. Mark is ONE number for the firewall mark
// and the routing table, per interface (base + the interface's listen port), so
// two awg interfaces on one node never take each other's ip rule down.
type ChainUserCoreTProxy struct {
	Port int    `json:"port"`
	Mark uint32 `json:"mark"`
}

// ChainUserCoreSocks mirrors ChainUserCoreSocks in shared/transport.ts: where a
// hysteria entry hands every user to the chain. A PORT and not an address: the
// hysteria adapter writes 127.0.0.1 itself, so a push cannot point it anywhere
// but another port on this machine.
type ChainUserCoreSocks struct {
	Port     int    `json:"port"`
	Username string `json:"username"`
	Password string `json:"password"`
}

type ChainSocks struct {
	// The way out this listener carries, as a cascade direction tag. 0 is the
	// "Auto" line that names no direction; direction tags are issued from a
	// counter starting at 1, so zero cannot collide with one.
	Tag int `json:"tag"`
	// Always loopback, always CHAIN_SOCKS_BASE + Tag. Sent rather than derived
	// here: the agent must open exactly these and no others, and a rule the
	// wire does not carry is one two programs keep in step by hand.
	Port int `json:"port"`
}

// NodeCascade mirrors NodeCascade in shared/transport.ts: this node's hop in a
// cascade, as a node-level block.
//
// It used to ride on the xray inbound, which put a node-level thing behind a
// per-inbound switch. A node has one chain, not one per door.
//
// Engine names the node's ROUTER, the one core that draws the stages and knows
// every way out. It decides WHICH adapter is handed the block: unlike the
// policy, this one is not broadcast, because two cores rendering it would fight
// over the link port. It is also the discriminant that will select the shape of
// Fragments once a second router exists, which is why Fragments stays raw here.
type NodeCascade struct {
	Engine    EngineName      `json:"engine"`
	Fragments json.RawMessage `json:"fragments"`
}
