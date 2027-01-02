package mirror

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

// An incomplete projection must not turn into a plausible default configuration.
var ErrConfigUnavailable = errors.New("subscription configuration data unavailable")
var ErrTemplateOverride = errors.New("saved subscription template requires the authoritative renderer")

type presetChoice struct {
	id     string
	custom bool
}

func choosePreset(builtin, custom *string) presetChoice {
	if custom != nil && *custom != "" {
		return presetChoice{*custom, true}
	}
	if builtin != nil {
		switch *builtin {
		case "proxy-all", "ru-split", "cn-split":
			return presetChoice{id: *builtin}
		}
	}
	return presetChoice{}
}

func (s Subscriber) effectivePreset(override string) presetChoice {
	if override != "" {
		return presetChoice{id: override}
	}
	selected := choosePreset(s.User.RoutingPreset, s.User.CustomRoutingPresetID)
	if selected.id == "" {
		for _, id := range s.memberships {
			p := s.squadPresets[id]
			if p.id == "" {
				continue
			}
			if selected.id != "" && selected != p {
				selected = presetChoice{}
				break
			}
			selected = p
		}
	}
	return selected
}

func (s Subscriber) configOptions(format string, request ClientRequest, frame *render.ConfigFrame) (render.ConfigOptions, error) {
	var opts render.ConfigOptions
	if s.settings == nil || s.settings.Full == nil {
		return opts, ErrConfigUnavailable
	}
	f := s.settings.Full
	selected := s.effectivePreset(request.Routing)
	if selected.custom {
		rules, ok := f.OwnPresets[selected.id]
		if !ok || rules == nil {
			if format == "xkeen" {
				switch f.OwnPresetListFailures[selected.id] {
				case snapshot.PresetListMissing:
					return opts, fmt.Errorf("prepare device routing: %w", kernel.Refuse("DEVICE_RULE_LIST_UNAVAILABLE", "A referenced device rule list is unavailable"))
				case snapshot.PresetListTooLarge:
					return opts, fmt.Errorf("prepare device routing: %w", kernel.Refuse("DEVICE_RULE_LIST_UNAVAILABLE", "Device routing rules exceed the client file limit"))
				}
			}
			return opts, ErrConfigUnavailable
		}
		opts.RoutingPreset, opts.OwnPresetRules = "proxy-all", rules
	} else if selected.id != "" {
		opts.RoutingPreset = selected.id
	} else {
		opts.RoutingPreset = f.RoutingPreset
	}
	if format != "singbox" && frame.UsesDomainLists() {
		if f.MihomoUnavailable && format != "xrayjson-array" {
			return opts, ErrConfigUnavailable
		}
		opts.Domains = f.DomainLists
	}
	if format == "xrayjson" || format == "xrayjson-array" || format == "xkeen" {
		// The public XKeen route passes routing rules but no fragmentation option.
		if format != "xkeen" {
			opts.TLSFragment = f.TLSFragment
			if request.Fragment != nil {
				opts.TLSFragment = *request.Fragment
			}
		}
		if frame.UsesDomainLists() {
			if f.XrayRulesUnavailable && format != "xrayjson-array" {
				return opts, ErrConfigUnavailable
			}
			opts.CustomRules = f.CustomRules
		}
	}
	return opts, nil
}

// PublicSettings returns a copy of the public metadata from the pinned catalog.
func (s Subscriber) PublicSettings() *snapshot.PublicSettings {
	if s.settings == nil {
		return nil
	}
	return clonePublicSettings(s.settings.Public)
}

func clonePublicSettings(settings *snapshot.PublicSettings) *snapshot.PublicSettings {
	out := clonePtr(settings)
	if out != nil {
		out.ProfileTitle = clonePtr(out.ProfileTitle)
	}
	return out
}

// PageSettings reads both public projections from one valid snapshot without
// doing a subscriber lookup. Older snapshots may omit either projection.
func (m *Mirror) PageSettings() (*snapshot.PublicSettings, *snapshot.PageSettings, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.fingerprint == "" || m.expiredLocked(m.clock.Now()) {
		return nil, nil, ErrCatalogUnavailable
	}
	if m.settings == nil {
		return nil, nil, nil
	}
	return clonePublicSettings(m.settings.Public), clonePageSettings(m.settings.Page), nil
}

// PageSettings returns an independent copy from the subscriber's pinned snapshot.
func (s Subscriber) PageSettings() *snapshot.PageSettings {
	if s.settings == nil {
		return nil
	}
	return clonePageSettings(s.settings.Page)
}

func clonePageSettings(settings *snapshot.PageSettings) *snapshot.PageSettings {
	out := clonePtr(settings)
	if out == nil {
		return nil
	}
	if out.AppIDs != nil {
		out.AppIDs = new(slices.Clone(*out.AppIDs))
	}
	if out.DeadTexts != nil {
		out.DeadTexts = &snapshot.PageDeadTexts{
			Expired:  clonePtr(out.DeadTexts.Expired),
			Limited:  clonePtr(out.DeadTexts.Limited),
			Disabled: clonePtr(out.DeadTexts.Disabled),
		}
	}
	return out
}

func cloneSettings(settings *snapshot.DirectSettings) *snapshot.DirectSettings {
	cfg := clonePtr(settings)
	if cfg == nil {
		return nil
	}
	cfg.Public = clonePublicSettings(cfg.Public)
	cfg.Page = clonePageSettings(cfg.Page)
	if cfg.Full == nil {
		return cfg
	}
	f := clonePtr(cfg.Full)
	f.RequestPolicy = cfg.Full.RequestPolicy.Clone()
	f.CustomRules = slices.Clone(f.CustomRules)
	for i, rule := range f.CustomRules {
		f.CustomRules[i] = slices.Clone(rule)
	}
	f.DomainLists.Direct = slices.Clone(f.DomainLists.Direct)
	f.DomainLists.Proxy = slices.Clone(f.DomainLists.Proxy)
	f.DomainLists.Block = slices.Clone(f.DomainLists.Block)
	f.OwnPresetListFailures = maps.Clone(f.OwnPresetListFailures)
	f.OwnPresets = make(map[string][]render.DeviceRouteRule, len(cfg.Full.OwnPresets))
	for id, rules := range cfg.Full.OwnPresets {
		copyRules := slices.Clone(rules)
		for i := range copyRules {
			copyRules[i].Match = slices.Clone(copyRules[i].Match)
		}
		f.OwnPresets[id] = copyRules
	}
	cfg.Full = f
	return cfg
}

func cloneFullHost(options *snapshot.FullHostOptions) *snapshot.FullHostOptions {
	f := clonePtr(options)
	if f != nil {
		if f.ClientFormatBlocks != nil {
			blocks := slices.Clone(*f.ClientFormatBlocks)
			f.ClientFormatBlocks = &blocks
		}
		f.ShadowTLS = clonePtr(f.ShadowTLS)
		f.VMessALPN = slices.Clone(f.VMessALPN)
		f.HysteriaObfsPassword = slices.Clone(f.HysteriaObfsPassword)
		f.HysteriaUpMbps = slices.Clone(f.HysteriaUpMbps)
		f.HysteriaDownMbps = slices.Clone(f.HysteriaDownMbps)
	}
	return f
}

// FORMAT_DOORS is applied before the builders' own transport checks. In the
// YAML family, a skipped transport can still reserve a display name.
func (h *indexedHost) configDoor(format string) bool {
	door := h.endpointKind()
	switch door {
	case "socks", "http", "vmess":
		return true // default VMess security is normalized to none by the service
	case "vless":
		return format != "clash-legacy"
	case "trojan":
		return format != "clash-legacy" || h.Link.SecurityLayer == "tls" || h.Link.SecurityLayer == "none"
	case "hysteria":
		return format != "clash-legacy" && format != "xrayjson"
	}
	if format == "xrayjson" || format == "xrayjson-array" {
		return false
	}
	switch door {
	case "shadowsocks":
		return format != "clash-legacy" || !strings.HasPrefix(h.Shadowsocks.Method, "2022-")
	case "tuic", "anytls", "shadowtls":
		return format != "clash-legacy"
	case "mieru":
		return format == "mihomo" || format == "stash"
	}
	return false
}

func (s Subscriber) buildConfig(rows []subscriptionLine, format string, opts render.ConfigOptions, describe bool, narrowing *ProtocolEmpty) (string, error) {
	endpoints := make([]render.ConfigEndpoint, 0, len(rows))
	xray := format == "xrayjson" || format == "xrayjson-array"
	hasFormatDoor := false
	for _, row := range rows {
		h := row.host
		if !h.servesHost(format, opts.Frame.IncludesHidden()) || !h.configDoor(format) {
			continue
		}
		hasFormatDoor = true
		f := h.Full
		if f == nil || extendedFormat(format) && !f.ExtendedFormats {
			return "", ErrConfigUnavailable
		}
		e, err := s.configEndpoint(row)
		if err != nil {
			return "", err
		}
		if xray && e.Protocol == "xray" && e.Link.Fingerprint == nil {
			e.Link.Fingerprint = new(string) // generateSubscription supplies an empty string when unset
		}
		if e.TransportServed(format) {
			if format == "singbox" && f.SingboxUnavailable || !xray && format != "singbox" && f.MihomoUnavailable {
				return "", ErrConfigUnavailable
			}
			if describe && format != "singbox" && format != "xrayjson" {
				if s.policy == nil || f.DescriptionUnavailable {
					return "", ErrConfigUnavailable
				}
				e.ServerDescription = f.ServerDescription
			}
		} else if xray {
			// Xray allocates tags after filtering unsupported transports.
			continue
		}
		endpoints = append(endpoints, e)
	}
	// Fastify checks endpointsForFormat before the builder's transport filtering.
	if narrowing != nil && !hasFormatDoor {
		return "", narrowing
	}
	switch format {
	case "singbox":
		body, err := render.BuildSingbox(endpoints, opts)
		return body, wrapRenderError("singbox", err)
	case "mihomo":
		body, err := render.BuildMihomo(endpoints, opts)
		return body, wrapRenderError("mihomo", err)
	case "stash":
		body, err := render.BuildStash(endpoints, opts)
		return body, wrapRenderError("stash", err)
	case "clash-legacy":
		body, err := render.BuildClashLegacy(endpoints, opts)
		return body, wrapRenderError("clash", err)
	case "xrayjson":
		body, err := render.BuildXrayJSON(endpoints, opts)
		return body, wrapRenderError("xrayjson", err)
	case "xrayjson-array":
		f := s.settings.Full
		if len(endpoints) > 0 && opts.Frame.UsesDomainLists() && (f.MihomoUnavailable || f.XrayRulesUnavailable) {
			return "", ErrConfigUnavailable
		}
		body, err := render.BuildXrayJSONArray(endpoints, opts)
		return body, wrapRenderError("xrayjson-array", err)
	default:
		return "", ErrDirectUnsupported
	}
}

func (s Subscriber) configEndpoint(row subscriptionLine) (render.ConfigEndpoint, error) {
	h := row.host
	f := h.Full
	uuid := s.User.Credentials.XrayUUID
	e := render.ConfigEndpoint{Link: h.Link, Key: h.ID, NodeID: h.NodeID, PathSet: f.PathSet, HostHeaderSet: f.HostHeaderSet, SurgePortRange: f.SurgePortRange}
	e.Link.Name = row.name
	switch {
	case h.Extra != nil:
		o := h.Extra
		e.Protocol = o.Kind
		switch o.Kind {
		case "vmess", "socks", "http":
			e.Protocol, e.Subprotocol = "xray", o.Kind
			e.Link.UUID, e.Password, e.Username = uuid, uuid, s.User.Username
			if o.Kind == "vmess" {
				e.Link.AllowInsecure = f.VMessAllowInsecure
				if e.Link.SecurityLayer != "tls" {
					e.Link.ALPN = f.VMessALPN
				}
				if e.Link.SecurityLayer != "tls" {
					e.Link.SecurityLayer = "none"
				}
				if o.XHTTPMode != nil {
					e.Link.XHTTPMode = *o.XHTTPMode
				}
			}
		case "anytls", "tuic":
			e.Link.UUID = uuid
			e.Password = render.DerivedPassword(uuid, o.Kind)
			e.ServerName, e.CongestionControl = o.ServerName, o.CongestionControl
			if e.ServerName == "" {
				e.ServerName = "www.bing.com"
			}
			if o.Kind == "tuic" && e.CongestionControl == "" {
				e.CongestionControl = "bbr"
			}
		case "shadowtls":
			if f.ShadowTLS == nil {
				return e, ErrConfigUnavailable
			}
			e.Handshake, e.SSMethod, e.SSPassword = f.ShadowTLS.Handshake, f.ShadowTLS.Method, f.ShadowTLS.Password
			e.Password = render.DerivedPassword(uuid, "shadowtls")
		case "mieru":
			e.Username, e.Password = s.User.Username, uuid
		default:
			return e, ErrDirectUnsupported
		}
	case h.Hysteria != nil:
		e.Protocol, e.Hysteria, e.Password = "hysteria", h.Hysteria, s.User.Credentials.HysteriaPassword
		e.CertServerName, e.CertPEM = f.HysteriaTLSName, f.HysteriaCertPEM
		e.XrayUpMbps, e.XrayDownMbps = f.HysteriaXrayUpMbps, f.HysteriaXrayDownMbps
		e.UpMbps, e.DownMbps, e.ObfsPassword = f.HysteriaUpMbps, f.HysteriaDownMbps, f.HysteriaObfsPassword
		e.PortStart, e.PortEnd = f.HysteriaPortStart, f.HysteriaPortEnd
	case h.Shadowsocks != nil:
		e.Protocol, e.Method, e.Password = "shadowsocks", h.Shadowsocks.Method, h.Shadowsocks.ClientPassword(uuid)
	default:
		e.Protocol, e.Subprotocol, e.Link.UUID = "xray", strings.TrimPrefix(h.Kind, "cascade-"), uuid
		if row.route != nil {
			e.Key = h.ID + "|route-" + strconv.Itoa(row.route.tag)
			e.RouteLabel = &row.name
			e.Link.UUID = taggedUUID(uuid, row.route.tag)
		}
	}
	if e.Link.NetworkName() == "xhttp" && e.Link.XHTTPMode != "" {
		e.XHTTPMode = &e.Link.XHTTPMode
	}
	return e, nil
}
