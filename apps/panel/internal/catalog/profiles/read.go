// Package profiles holds the profiles: what a node serves users with. Here the read
// that is Catalog's alone, which host fields mean anything for a profile; the profile
// with who it reaches is in views. The writes come with slice 3.
package profiles

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

// CodeNotFound is the refusal of a profile id of nothing.
const CodeNotFound = "NOT_FOUND"

// Field is what one host field means for a profile. Inherited is what the host gets
// when it leaves the field empty; absent and null are two answers, so the field is
// written as a map (host-fields.ts:52-66).
type Field map[string]any

type store interface {
	List(ctx context.Context, f catalog.ProfileFilter) ([]catalog.Profile, error)
}

// Reader answers the reads.
type Reader struct{ store store }

// New builds the reader.
func New(s store) *Reader { return &Reader{store: s} }

// HostFields gives the host fields of a profile.
func (r *Reader) HostFields(ctx context.Context, id uuid.UUID) (map[string]Field, error) {
	rows, err := r.store.List(ctx, catalog.ProfileFilter{ProfileID: &id})
	if err != nil {
		return nil, fmt.Errorf("profile: %w", err)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("profile not found: %w", kernel.Refuse(CodeNotFound, fmt.Sprintf("Profile %s not found", id)))
	}
	return ResolveHostFields(rows[0].Protocol, rows[0].Config), nil
}

func universal() []string {
	return []string{
		"remark", "priority", "enabled", "addressOverride", "portOverride", "disableForFormats", "serverDescription", "isHidden",
	}
}

func tlsAndTransport() []string {
	return []string{
		"sniOverride", "hostHeaderOverride", "pathOverride", "fingerprintOverride", "alpn", "allowInsecure", "securityLayer",
	}
}

// The transports with an HTTP layer, so a path and a Host header exist.
func httpTransport(network string) bool {
	return network == "ws" || network == "xhttp" || network == "httpupgrade"
}

// unsupportedBecause says why the TLS fields of a protocol cannot reach the client,
// for the operator to read; false for xray and a protocol it does not know.
func unsupportedBecause(protocol string) (string, bool) {
	switch protocol {
	case "hysteria":
		return "Hysteria2 negotiates its own TLS over QUIC and takes the SNI from the address it dials", true
	case "naive":
		return "NaiveProxy serves a real certificate for the hostname in the profile and imitates Chromium, nothing here is client-tunable", true
	case "shadowsocks":
		return "Shadowsocks has no TLS layer", true
	case "mtproto":
		return "the masquerade domain is baked into each user secret, it is set on the profile and cannot vary per host", true
	case "mieru":
		return "Mieru uses its own obfuscation, not TLS", true
	case "amneziawg":
		return "AmneziaWG hands out a wg-quick config, there is no TLS layer to override", true
	}
	return "", false
}

// ResolveHostFields is resolveHostFields (host-fields.ts:192-260): the field set is a
// property of the profile's protocol and config, binding overrides are not read.
func ResolveHostFields(protocol string, config json.RawMessage) map[string]Field {
	var cfg map[string]any
	if json.Unmarshal(config, &cfg) != nil || cfg == nil {
		cfg = map[string]any{}
	}
	out := map[string]Field{}
	for _, f := range universal() {
		out[f] = Field{"supported": true, "inherited": nil}
	}
	if protocol == "xray" {
		resolveXray(cfg, out)
		return out
	}
	reason, known := unsupportedBecause(protocol)
	if !known {
		return out
	}
	if protocol == "naive" {
		out["addressOverride"] = Field{"supported": true, "inherited": cfg["hostname"]}
	}
	for _, f := range tlsAndTransport() {
		out[f] = Field{"supported": false, "reason": reason}
	}
	return out
}

func resolveXray(cfg map[string]any, out map[string]Field) {
	security := orDefault(cfg["security"], "reality")
	network := orDefault(cfg["network"], "raw")
	networkName, _ := network.(string)
	httpish := httpTransport(networkName)

	sni := Field{"supported": true}
	switch {
	case cfg["realityMode"] == "self-steal":
		sni["inherited"] = nil
		sni["reason"] = "self-steal uses each node's own domain, so the inherited value differs per node"
	case security == "tls":
		sni["inherited"] = cfg["tlsServerName"]
	case security == "reality":
		sni["inherited"] = first(cfg["realityServerNames"])
	default:
		sni["inherited"] = nil
		sni["reason"] = "this profile serves no TLS itself; set a value only when a CDN terminates TLS in front of it"
	}
	out["sniOverride"] = sni

	if security == "none" {
		out["fingerprintOverride"] = Field{"supported": false, "inherited": nil, "reason": "the client fakes a TLS fingerprint only when it speaks TLS"}
	} else {
		out["fingerprintOverride"] = Field{"supported": true, "inherited": orDefault(cfg["fingerprint"], "chrome")}
	}
	if httpish {
		out["pathOverride"] = Field{"supported": true, "inherited": orDefault(cfg["path"], "/")}
		out["hostHeaderOverride"] = Field{"supported": true, "inherited": cfg["host"]}
	} else {
		out["pathOverride"] = Field{"supported": false, "inherited": nil, "reason": fmt.Sprintf("the %v transport carries no path", network)}
		out["hostHeaderOverride"] = Field{"supported": false, "inherited": nil, "reason": fmt.Sprintf("the %v transport sends no Host header", network)}
	}
	for _, f := range []string{"alpn", "allowInsecure", "securityLayer"} {
		out[f] = Field{"supported": true, "inherited": nil}
	}
}

// orDefault is JavaScript's ??: absent and null both take the default.
func orDefault(v, def any) any {
	if v == nil {
		return def
	}
	return v
}

// first is list?.[0] ?? null on a stored array.
func first(v any) any {
	if list, ok := v.([]any); ok && len(list) > 0 {
		return list[0]
	}
	return nil
}
