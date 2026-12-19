// Package chainconfig renders the chain process's sing-box config for one node and
// the awg-quick config of a leg tunnel's end (chain.config.ts, cascade-tunnel.ts).
// Pure: everything arrives in the input, and the same input renders the same JSON.
// Objects are maps, so key order is Go's; equality with the old renderer is that of
// canonicalJson (render-drift.ts:32), which is what the comparison and the push's
// fingerprint read.
package chainconfig

import "github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract/linkmaterial"

type Reality = linkmaterial.Reality
type LinkTLS = linkmaterial.LinkTLS
type LinkCred = linkmaterial.LinkCred

// LegOut is a leg out of this node towards the next hop, carrying one direction.
type LegOut struct {
	Tag    int      `json:"tag"`
	Host   string   `json:"host"`
	Cred   LinkCred `json:"cred"`
	Via    string   `json:"via,omitempty"`
	Source string   `json:"source,omitempty"`
}

// ForeignOut is a way out through a named outbound, dialled by the last position.
type ForeignOut struct {
	Tag    int            `json:"tag"`
	Type   string         `json:"type"`
	Config map[string]any `json:"config"`
}

// LegClient is one credential arriving on the leg in, with the direction it is for.
type LegClient struct {
	Tag     int     `json:"tag"`
	UUID    *string `json:"uuid,omitempty"`
	ShortID *string `json:"shortId,omitempty"`
}

// LegIn is the leg this node receives on.
type LegIn struct {
	Cred    LinkCred    `json:"cred"`
	Clients []LegClient `json:"clients"`
	Listen  []string    `json:"listen,omitempty"`
	GRE     bool        `json:"gre,omitempty"`
}

// Policy is a route policy as the entry's chain carries it (chain-policy.ts). The
// matchers stay as JSON objects: they are merged into rules as they are.
type Policy struct {
	Ordinal  int            `json:"ordinal"`
	Block    map[string]any `json:"block"`
	Direct   map[string]any `json:"direct"`
	BlockIP  map[string]any `json:"blockIp,omitempty"`
	DirectIP map[string]any `json:"directIp,omitempty"`
}

// RuleSet is a rule-set file the config names.
type RuleSet struct {
	Tag    string `json:"tag"`
	Path   string `json:"path"`
	File   string `json:"file,omitempty"`
	Set    string `json:"set,omitempty"`
	SetTag string `json:"setTag,omitempty"`
}

// TProxy is an AmneziaWG entry's hand-off: its users arrive without a login.
type TProxy struct {
	Ordinal int `json:"ordinal"`
}

// Warp is an exit's Cloudflare WARP egress.
type Warp struct {
	PrivateKey string   `json:"privateKey"`
	Address    []string `json:"address"`
	PublicKey  string   `json:"publicKey,omitempty"`
	Endpoint   string   `json:"endpoint,omitempty"`
	Reserved   []int    `json:"reserved,omitempty"`
	MTU        int      `json:"mtu,omitempty"`
}

// ExitPolicy is an exit's node policy as route rules, and its WARP egress.
type ExitPolicy struct {
	Rules []map[string]any `json:"rules"`
	Warp  *Warp            `json:"warp,omitempty"`
}

// Input is one node's chain (ChainRenderInput).
type Input struct {
	Role          string       `json:"role"`
	SocksPassword string       `json:"socksPassword"`
	DirectionTags []int        `json:"directionTags,omitempty"`
	Out           []LegOut     `json:"out,omitempty"`
	Foreign       []ForeignOut `json:"foreign,omitempty"`
	In            *LegIn       `json:"in,omitempty"`
	Policies      []Policy     `json:"policies,omitempty"`
	RuleSets      []RuleSet    `json:"ruleSets,omitempty"`
	TProxy        *TProxy      `json:"tproxy,omitempty"`
	ExitPolicy    *ExitPolicy  `json:"exitPolicy,omitempty"`
	SelfHost      string       `json:"selfHost,omitempty"`
	GRE           bool         `json:"gre,omitempty"`
}
