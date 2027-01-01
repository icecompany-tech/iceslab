// Package render builds what a push sends a node (c2-core.md, «Срез 2: план»): the
// request of inbounds.queue.ts:445 piece by piece, read only. Material the old push
// minted on the way (the hysteria pair, the AmneziaWG 3.1 geometry) is read as
// stored; where it is missing the render refuses, naming it, since minting is
// Fleet's command and comes with slice 4.
package render

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"strings"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/cascadeconfig"
	"github.com/icecompany-tech/iceslab/packages/contract"
)

// MaterialMissing is a render that needs material the panel has not minted for the
// node yet: the old push would have minted it here.
type MaterialMissing struct {
	Node     uuid.UUID
	Material string
}

func (e *MaterialMissing) Error() string {
	return fmt.Sprintf("node %s: no %s yet, the push mints it", e.Node, e.Material)
}

type pushed interface {
	Bindings(ctx context.Context, node uuid.UUID) ([]catalog.PushedBinding, error)
}

type nodes interface {
	RenderFacts(ctx context.Context, id uuid.UUID) (fleet.RenderFacts, bool, error)
}

// Renderer reads what a push is built from.
type Renderer struct {
	pushed pushed
	nodes  nodes
	chain  *ChainSources
}

// New builds the renderer.
func New(p pushed, n nodes) *Renderer { return &Renderer{pushed: p, nodes: n} }

// Request is the push for a node, nil when nothing is pushed to it: no such node,
// deleted, or disabled (fetchNode, inbounds.queue.ts:114-119). Built so far: the
// inbounds and the resolver and, with WithChain, the cascade, the chain and the
// node policy (buildApplyInboundsRequest, inbounds.queue.ts:445-495).
func (r *Renderer) Request(ctx context.Context, node uuid.UUID) (*contract.ApplyInboundsRequest, error) {
	facts, found, err := r.nodes.RenderFacts(ctx, node)
	if err != nil {
		return nil, fmt.Errorf("node: %w", err)
	}
	if !found || facts.Deleted || facts.Status == "disabled" {
		return nil, nil
	}
	var legacy json.RawMessage
	if r.chain != nil {
		if legacy, err = r.legacyFragments(ctx, node); err != nil {
			return nil, err
		}
	}
	inbounds, carried, err := r.inbounds(ctx, node, facts, legacy)
	if err != nil {
		return nil, err
	}
	req := &contract.ApplyInboundsRequest{Inbounds: inbounds}
	if carried {
		req.Cascade = &contract.NodeCascade{Engine: "xray", Fragments: legacy}
	}
	if r.chain != nil {
		bindings, err := r.pushed.Bindings(ctx, node)
		if err != nil {
			return nil, fmt.Errorf("pushed bindings: %w", err)
		}
		if req.Chain, err = r.chainFor(ctx, node, facts, bindings); err != nil {
			return nil, err
		}
		explained, err := r.Explain(ctx, node, drawingOf(req.Chain, req.Cascade != nil))
		if err != nil {
			return nil, err
		}
		if explained.Policy != nil {
			if req.Policy, err = marshal(explained.Policy); err != nil {
				return nil, err
			}
		}
	}
	if dns := bytes.TrimSpace(facts.DNS); len(dns) > 0 && string(dns) != "null" {
		req.Dns = json.RawMessage(dns)
	}
	if req.Chain != nil && req.Chain.UserCore != nil && req.Chain.UserCore.Engine == "xray" {
		u := req.Chain.UserCore
		if u.Fragments, err = baseProfileRules(u.Fragments); err != nil {
			return nil, err
		}
	}
	return req, nil
}

// Full sync prepares geometry only. Scoped profile doors require
// a revision-bound reconcile, never a subsequent unguarded addUsers.
func baseProfileRules(raw json.RawMessage) (json.RawMessage, error) {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return nil, fmt.Errorf("invalid handover fragments")
	}
	if len(obj["routingRules"]) == 0 {
		return raw, nil
	}
	var rules []json.RawMessage
	if json.Unmarshal(obj["routingRules"], &rules) != nil {
		return nil, fmt.Errorf("invalid handover rules")
	}
	var kept []json.RawMessage
	for _, b := range rules {
		var r struct{ OutboundTag string }
		if json.Unmarshal(b, &r) != nil {
			return nil, fmt.Errorf("invalid handover rule")
		}
		if strings.HasPrefix(r.OutboundTag, "cascade-link-out-chain-d") && strings.Contains(r.OutboundTag, "-p") {
			continue
		}
		kept = append(kept, b)
	}
	if len(kept) == len(rules) {
		return raw, nil
	}
	var trap struct{ OutboundTag, VlessRoute string }
	if len(kept) == 0 || json.Unmarshal(kept[len(kept)-1], &trap) != nil || trap.OutboundTag != "blocked" || trap.VlessRoute == "" {
		return nil, fmt.Errorf("missing handover trap")
	}
	b, err := json.Marshal(kept)
	if err != nil {
		return nil, fmt.Errorf("encode handover rules: %w", err)
	}
	obj["routingRules"] = b
	data, err := json.Marshal(obj)
	if err != nil {
		return nil, fmt.Errorf("encode handover fragments: %w", err)
	}
	return data, nil
}

// object is a JSON object as the old push spreads it: anything else is {}.
func object(raw []byte) map[string]any {
	var v map[string]any
	if json.Unmarshal(raw, &v) != nil || v == nil {
		return map[string]any{}
	}
	return v
}

// inbounds is fetchEnabledInbounds (inbounds.queue.ts:206-427): the pushed bindings
// by port then id, each profile's config under its binding's overrides, and what the
// push adds per protocol and per node. The legacy cascade rides on the first xray
// inbound; carried says it found one (legacyCascadeAsPushed).
func (r *Renderer) inbounds(ctx context.Context, node uuid.UUID, facts fleet.RenderFacts, cascade json.RawMessage) ([]contract.InboundDto, bool, error) {
	bindings, err := r.pushed.Bindings(ctx, node)
	if err != nil {
		return nil, false, fmt.Errorf("pushed bindings: %w", err)
	}
	needs3 := false
	for _, b := range bindings {
		needs3 = needs3 || (b.Protocol == "amneziawg" && b.AwgProtocol != nil && *b.AwgProtocol == 3)
	}
	var geometry3 any
	if needs3 {
		geometry3 = awg3Geometry(facts.Awg3Geometry)
		if geometry3 == nil {
			return nil, false, &MaterialMissing{Node: node, Material: "awg3_geometry"}
		}
	}
	type built struct {
		dto    contract.InboundDto
		config map[string]any
	}
	list := make([]built, 0, len(bindings))
	for _, b := range bindings {
		config := object(b.Config)
		for k, v := range object(b.Overrides) {
			config[k] = v
		}
		id := b.ID.String()
		if b.Protocol == "mtproto" {
			if domain, ok := config["domain"].(string); ok && domain != "" {
				config["secret"] = mtprotoSecret(id, domain)
			}
		}
		if b.Protocol == "xray" {
			config["inboundId"] = id
			// Both subscription clients omit Vision without TLS. Match the
			// effective binding even when a profile supplied a default flow.
			if config["security"] == "none" {
				delete(config, "flow")
			}
		}
		if b.Protocol == "amneziawg" {
			config["listenPort"] = b.Port
			config["inboundId"] = id
			if b.AwgProtocol != nil && *b.AwgProtocol == 3 && geometry3 != nil {
				config["awgProtocol"] = 3
				config["geometry3"] = geometry3
			}
		}
		dto := contract.InboundDto{ID: id, Name: b.ProfileName, Protocol: contract.ProtocolName(b.Protocol), Port: int(b.Port)}
		if b.Engine != nil {
			dto.Engine = contract.EngineName(*b.Engine)
		}
		list = append(list, built{dto: dto, config: config})
	}

	selfSteal, hysteria := false, false
	for _, b := range list {
		selfSteal = selfSteal || (b.dto.Protocol == "xray" && b.config["realityMode"] == "self-steal")
		hysteria = hysteria || b.dto.Protocol == "hysteria"
	}
	if selfSteal || hysteria {
		if acme := acmeHostname(facts.Address); acme != "" {
			for _, b := range list {
				if b.dto.Protocol == "hysteria" {
					b.config["hostname"] = acme
				}
			}
		} else if host := selfSignedHost(facts.Address); host != "" {
			usesNodePair := false
			for _, b := range list {
				usesNodePair = usesNodePair || (b.dto.Protocol == "hysteria" && (b.dto.Engine == "" || b.dto.Engine == "hysteria" || b.dto.Engine == "singbox"))
			}
			if usesNodePair {
				pair := hysteriaPair(facts.HysteriaTLS)
				if pair == nil || pair["host"] != host {
					return nil, false, &MaterialMissing{Node: node, Material: "hysteria_tls"}
				}
				for _, b := range list {
					if b.dto.Protocol == "hysteria" && (b.dto.Engine == "" || b.dto.Engine == "hysteria" || b.dto.Engine == "singbox") {
						b.config["tlsCertPem"], b.config["tlsKeyPem"] = pair["certPem"], pair["keyPem"]
					}
				}
			}
		}
		if facts.Domain != nil && *facts.Domain != "" {
			for _, b := range list {
				if b.dto.Protocol == "xray" && b.config["realityMode"] == "self-steal" {
					b.config["realityServerNames"] = []any{*facts.Domain}
				}
			}
		}
	}

	// The cascade rides on the first xray inbound, while the node's WARP account
	// is copied to every native xray inbound. The xray agent renders one route per
	// inbound and de-duplicates identical credentials into one WireGuard outbound;
	// foreign engines must not receive an xray-only WARP block.
	carried := false
	for _, b := range list {
		if b.dto.Protocol != "xray" {
			continue
		}
		if cascade != nil && !carried {
			b.config["cascade"], carried = cascade, true
		}
		if !nativeXrayInbound(b.dto) {
			continue
		}
		if facts.WarpEnabled {
			acct := object(facts.WarpAccount)
			secret, _ := acct["secretKey"].(string)
			address, _ := acct["address"].([]any)
			if secret != "" && len(address) > 0 {
				warp := map[string]any{}
				for _, k := range []string{"secretKey", "address", "publicKey", "endpoint", "reserved"} {
					if v, has := acct[k]; has {
						warp[k] = v
					}
				}
				b.config["warp"] = warp
			}
		}
	}

	out := make([]contract.InboundDto, 0, len(list))
	for _, b := range list {
		raw, err := marshal(b.config)
		if err != nil {
			return nil, false, fmt.Errorf("inbound %s: %w", b.dto.ID, err)
		}
		b.dto.Config = raw
		out = append(out, b.dto)
	}
	return out, carried, nil
}

func nativeXrayInbound(in contract.InboundDto) bool {
	return in.Protocol == "xray" && (in.Engine == "" || in.Engine == "xray")
}

// drawingOf is cascadeXrayDrawingOf over what the push carries.
func drawingOf(chain *contract.NodeChain, legacy bool) cascadeconfig.Drawing {
	engine := ""
	if chain != nil && chain.UserCore != nil {
		engine = string(chain.UserCore.Engine)
	}
	return cascadeconfig.DrawingOf(chain != nil, engine, legacy)
}

// marshal writes JSON as the old backend does: no HTML escaping.
func marshal(v any) (json.RawMessage, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("json: %w", err)
	}
	return json.RawMessage(bytes.TrimRight(buf.Bytes(), "\n")), nil
}

// mtprotoSecret is the Fake-TLS secret of an inbound: ee, the first 16 bytes of
// sha256(inboundId:domain), the domain in hex (core-adapters/mtproto).
func mtprotoSecret(inboundID, domain string) string {
	sum := sha256.Sum256([]byte(inboundID + ":" + domain))
	return "ee" + hex.EncodeToString(sum[:16]) + hex.EncodeToString([]byte(domain))
}

// hostFromAddress is the host of host[:port], bracketed IPv6 kept, a bare IPv6 as is
// (subscription.formats.ts).
func hostFromAddress(address string) string {
	if strings.HasPrefix(address, "[") {
		if i := strings.Index(address, "]"); i != -1 {
			return address[:i+1]
		}
		return address
	}
	if strings.Count(address, ":") > 1 {
		return address
	}
	host, _, _ := strings.Cut(address, ":")
	return host
}

func bareHost(address string) string {
	host := strings.ToLower(hostFromAddress(strings.TrimSpace(address)))
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	return host
}

// acmeHostname is the name a public CA issues for, "" for an IP or a single label
// (acme-hostname.ts).
func acmeHostname(address string) string {
	host := bareHost(address)
	if host == "" || net.ParseIP(host) != nil || !strings.Contains(host, ".") {
		return ""
	}
	return host
}

// selfSignedHost is the host a node's self-signed pair is for, "" when ACME takes
// its name (hysteria-tls-shape.ts, selfSignedHostFor).
func selfSignedHost(address string) string {
	if address == "" || acmeHostname(address) != "" {
		return ""
	}
	return bareHost(address)
}

// hysteriaPair is the stored pair when every field is a non-empty string.
func hysteriaPair(raw []byte) map[string]any {
	v := object(raw)
	for _, k := range []string{"certPem", "keyPem", "host", "certSha256", "createdAt"} {
		if s, ok := v[k].(string); !ok || s == "" {
			return nil
		}
	}
	return v
}

// awg3Geometry is the stored geometry when it carries its key (readAwg3Geometry).
func awg3Geometry(raw []byte) any {
	v := object(raw)
	if _, ok := v["headerProtectionKey"].(string); !ok {
		return nil
	}
	return v
}
