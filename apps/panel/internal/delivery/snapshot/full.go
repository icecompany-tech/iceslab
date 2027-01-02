package snapshot

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot/sqlcgen"
)

type FullHostOptions struct {
	PublicJSON              json.RawMessage   `json:"publicJson,omitempty"`
	ClientFormatBlocks      *[]string         `json:"clientFormatBlocks,omitempty"`
	SurgePortRange          string            `json:"surgePortRange,omitempty"`
	SurgeHoppingUnavailable bool              `json:"surgeHoppingUnavailable,omitempty"`
	PathSet                 bool              `json:"pathSet,omitempty"`
	HostHeaderSet           bool              `json:"hostHeaderSet,omitempty"`
	StashDisabled           bool              `json:"stashDisabled,omitempty"`
	ClashLegacyDisabled     bool              `json:"clashLegacyDisabled,omitempty"`
	XrayJSONDisabled        bool              `json:"xrayJsonDisabled,omitempty"`
	XrayJSONArrayDisabled   bool              `json:"xrayJsonArrayDisabled,omitempty"`
	ExtendedFormats         bool              `json:"extendedFormats,omitempty"`
	HysteriaXrayUpMbps      string            `json:"hysteriaXrayUpMbps,omitempty"`
	HysteriaXrayDownMbps    string            `json:"hysteriaXrayDownMbps,omitempty"`
	ServerDescription       string            `json:"serverDescription,omitempty"`
	DescriptionUnavailable  bool              `json:"descriptionUnavailable,omitempty"`
	SingboxDisabled         bool              `json:"singboxDisabled,omitempty"`
	MihomoDisabled          bool              `json:"mihomoDisabled,omitempty"`
	SingboxUnavailable      bool              `json:"singboxUnavailable,omitempty"`
	MihomoUnavailable       bool              `json:"mihomoUnavailable,omitempty"`
	VMessALPN               []string          `json:"vmessAlpn,omitempty"`
	VMessAllowInsecure      bool              `json:"vmessAllowInsecure,omitempty"`
	HysteriaTLSName         string            `json:"hysteriaTlsName,omitempty"`
	HysteriaCertPEM         string            `json:"hysteriaCertPem,omitempty"`
	HysteriaUpMbps          json.RawMessage   `json:"hysteriaUpMbps,omitempty"`
	HysteriaDownMbps        json.RawMessage   `json:"hysteriaDownMbps,omitempty"`
	HysteriaObfsPassword    json.RawMessage   `json:"hysteriaObfsPassword,omitempty"`
	HysteriaPortStart       string            `json:"hysteriaPortStart,omitempty"`
	HysteriaPortEnd         string            `json:"hysteriaPortEnd,omitempty"`
	ShadowTLS               *ShadowTLSOptions `json:"shadowtls,omitempty"`
}

type ShadowTLSOptions struct {
	Handshake string `json:"handshake"`
	Method    string `json:"method"`
	Password  string `json:"password"`
}

type FullSettings struct {
	JSONCatalog          bool              `json:"jsonCatalog,omitempty"`
	ClientFormats        bool              `json:"clientFormats,omitempty"`
	TLSFragment          bool              `json:"tlsFragment,omitempty"`
	XrayRulesUnavailable bool              `json:"xrayRulesUnavailable,omitempty"`
	CustomRules          []json.RawMessage `json:"-"` // chunked requestRoutingPart records

	RequestPolicy          *RequestPolicy                      `json:"-"` // dedicated, hashed records
	RoutingPreset          string                              `json:"routingPreset"`
	SingboxDefaultOverride bool                                `json:"singboxDefaultOverride,omitempty"`
	MihomoDefaultOverride  bool                                `json:"mihomoDefaultOverride,omitempty"`
	MihomoUnavailable      bool                                `json:"mihomoUnavailable,omitempty"`
	DomainLists            render.ConfigDomains                `json:"-"` // independent, bounded records
	OwnPresets             map[string][]render.DeviceRouteRule `json:"-"` // independent, bounded records
	OwnPresetListFailures  map[string]PresetListFailure        `json:"-"` // optional records for failed expansions
}

func fullHostOptions(r sqlcgen.DirectCandidatesRow, h DirectHost) *FullHostOptions {
	f := &FullHostOptions{SingboxDisabled: r.SingboxDisabled, MihomoDisabled: r.MihomoDisabled, VMessAllowInsecure: r.VmessAllowInsecure,
		StashDisabled: r.StashDisabled, ClashLegacyDisabled: r.ClashLegacyDisabled, XrayJSONDisabled: r.XrayJsonDisabled, XrayJSONArrayDisabled: r.XrayJsonArrayDisabled, ExtendedFormats: true}
	blocks := nonNil(r.ClientFormatBlocks)
	f.ClientFormatBlocks = &blocks
	f.PathSet, f.HostHeaderSet = r.HasClientPath, r.HasClientHostHeader
	f.PublicJSON = projectPublicJSON(r.PublicJson)
	f.DescriptionUnavailable = r.DescriptionUnavailable || !validServerDescription(r.ServerDescription)
	if !f.DescriptionUnavailable {
		f.ServerDescription = r.ServerDescription
	}
	switch r.Protocol {
	case "xray":
		// Mihomo writes ALPN even with tls:false; the VMess link omits it.
		if r.Subprotocol == "vmess" && json.Unmarshal(r.VmessAlpn, &f.VMessALPN) != nil {
			f.MihomoUnavailable = true
		}
	case "shadowtls":
		var s ShadowTLSOptions
		if json.Unmarshal(r.ShadowtlsOptions, &s) != nil {
			f.SingboxUnavailable, f.MihomoUnavailable = true, true
			break
		}
		if s.Handshake == "" {
			s.Handshake = "www.microsoft.com"
		}
		if s.Method == "" {
			s.Method = "2022-blake3-aes-128-gcm"
		}
		f.ShadowTLS = &s
	case "hysteria":
		var ports [2]json.RawMessage
		if json.Unmarshal(r.SurgeHopping, &ports) != nil {
			f.SurgeHoppingUnavailable = true
		} else {
			start, okStart := truthyScalar(ports[0])
			end, okEnd := truthyScalar(ports[1])
			f.SurgeHoppingUnavailable = !okStart || !okEnd
			if start != "" && end != "" {
				f.SurgePortRange = start + "-" + end
			}
		}
		var p struct {
			Obfs, ServerUp, ServerDown, Start, End json.RawMessage
			TLSHost                                string
		}
		if json.Unmarshal(r.HysteriaOptions, &p) != nil {
			f.SingboxUnavailable, f.MihomoUnavailable = true, true
			break
		}
		// clientBandwidthClaim drops falsey numbers before Xray reads the endpoint.
		f.HysteriaXrayUpMbps = jsNumericParameter(p.ServerDown)
		if f.HysteriaXrayUpMbps == "0" {
			f.HysteriaXrayUpMbps = ""
		}
		f.HysteriaXrayDownMbps = jsNumericParameter(p.ServerUp)
		if f.HysteriaXrayDownMbps == "0" {
			f.HysteriaXrayDownMbps = ""
		}
		f.HysteriaPortStart, f.HysteriaPortEnd = jsNumericParameter(p.Start), jsNumericParameter(p.End)
		var up, down, obfs bool
		f.HysteriaUpMbps, up = truthyJSON(p.ServerDown)
		f.HysteriaDownMbps, down = truthyJSON(p.ServerUp)
		f.HysteriaObfsPassword, obfs = truthyJSON(p.Obfs)
		f.SingboxUnavailable = !up || !down || !obfs
		f.MihomoUnavailable = !obfs
		if h.Hysteria != nil && h.Hysteria.PinSHA256 != "" {
			f.HysteriaTLSName = p.TLSHost
			if validPublicCertificateChain(r.PublicCertificate) {
				f.HysteriaCertPEM = r.PublicCertificate
			} else {
				f.SingboxUnavailable = true
			}
		}
	}
	return f
}

// Fastify gates optional bandwidth and obfuscation by truthiness. For JSON
// builders the original scalar type matters even when a URI has the same text.
func truthyJSON(raw json.RawMessage) (json.RawMessage, bool) {
	s, ok := truthyScalar(raw)
	if !ok || s == "" {
		return nil, ok
	}
	if raw[0] == '"' || bytes.Equal(raw, []byte("true")) {
		return raw, true
	}
	switch s {
	case "Infinity", "-Infinity":
		return json.RawMessage("null"), true // JSON.stringify(non-finite number)
	default:
		return json.RawMessage(s), true
	}
}

// PEM decoding alone can skip leading garbage, including another PEM label.
// Consume every byte before preserving an operator-provided certificate.
func validPublicCertificateChain(s string) bool {
	const begin = "-----BEGIN CERTIFICATE-----"
	const end = "-----END CERTIFICATE-----"
	rest := strings.TrimSpace(s)
	if rest == "" {
		return false
	}
	for rest != "" {
		if !strings.HasPrefix(rest, begin) {
			return false
		}
		body, tail, ok := strings.Cut(rest[len(begin):], end)
		if !ok || strings.Contains(body, "-----") {
			return false
		}
		block, extra := pem.Decode([]byte(begin + body + end))
		if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 || len(extra) != 0 {
			return false
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return false
		}
		rest = strings.TrimSpace(tail)
	}
	return true
}

// These bounds cover the TypeScript input schemas, including UTF-16 strings
// expanded as JSON escapes. The wire splits large valid values into records.
const (
	maxDomainPayload = 4 << 20
	maxPresetPayload = 128 << 20
)

func readFullSettings(ctx context.Context, q *sqlcgen.Queries) (*FullSettings, error) {
	r, err := q.FullConfigSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("full subscription settings: %w", err)
	}
	s := &FullSettings{JSONCatalog: true, ClientFormats: true, RoutingPreset: r.RoutingPreset, SingboxDefaultOverride: r.SingboxDefaultOverride, MihomoDefaultOverride: r.MihomoDefaultOverride}
	if json.Unmarshal(r.DomainLists, &s.DomainLists) != nil || !configFits(s.DomainLists, maxDomainPayload) {
		s.DomainLists = render.ConfigDomains{}
		s.MihomoUnavailable = true
	}
	s.TLSFragment = r.TlsFragment
	if json.Unmarshal(r.CustomRules, &s.CustomRules) != nil {
		s.CustomRules = nil
		s.XrayRulesUnavailable = true
	} else if len(s.CustomRules) == 0 {
		// No client rule records are emitted for an empty list.
		s.CustomRules = nil
	}
	s.OwnPresets, s.OwnPresetListFailures, err = readDevicePresets(ctx, q)
	if err != nil {
		return nil, err
	}
	s.RequestPolicy, err = readRequestPolicy(ctx, q, r.DefaultFormat)
	return s, err
}

func configFits(v any, limit int) bool {
	b, err := json.Marshal(v)
	return err == nil && len(b) <= limit
}
