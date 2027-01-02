package mirror

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

// ErrDirectUnsupported keeps a partial implementation from returning a
// plausible but incomplete list when another eligible host may change selection.
var ErrDirectUnsupported = errors.New("subscription outside the direct host renderer")

// AWG may need its first allocation or interface setup on the authoritative API.
var ErrAWGProvisioning = fmt.Errorf("%w: AWG provisioning required", ErrDirectUnsupported)
var ErrCatalogUnavailable = errors.New("direct host catalog unavailable")

func denied(reason string) error {
	return &kernel.Refusal{Code: "FORBIDDEN", Message: "Subscription is " + strings.ToLower(reason), Fields: map[string]any{"reason": reason}}
}

// DirectBody renders an explicitly selected format for a generic client.
// The operator comparison command calls it with the same mirror as the sub role.
// Public request gates, device tracking and format negotiation remain at the edge.
func (m *Mirror) DirectBody(token, format string) (string, error) {
	if format == "" {
		return "", ErrDirectUnsupported
	}
	return m.RequestBody(token, ClientRequest{Format: format})
}

// RequestBody resolves a client request and renders it from one held snapshot.
func (m *Mirror) RequestBody(token string, req ClientRequest) (string, error) {
	p, err := m.Prepare(token, req)
	if err != nil {
		return "", err
	}
	return p.Render(m.clock.Now())
}

// Prepared pins selection, template and membership to one revision during device authorization.
type Prepared struct {
	device             *deviceProof
	checked, refreshed bool
	publishUntil       time.Time
	Subscriber
	Format  string
	request ClientRequest
	frame   frameLoader
}

func (m *Mirror) Prepare(token string, req ClientRequest) (Prepared, error) {
	if err := req.validate(); err != nil {
		return Prepared{}, err
	}
	digest := sha256.Sum256([]byte(token))
	s, err := m.lookup(hex.EncodeToString(digest[:]))
	if err != nil {
		return Prepared{}, err
	}
	if token == "" {
		return Prepared{}, fmt.Errorf("prepare direct subscription: %w", kernel.Refuse("NOT_FOUND", "Subscription not found"))
	}
	return s.prepare(req)
}

func (s Subscriber) prepare(req ClientRequest) (Prepared, error) {
	format, ruleTemplate, err := s.selectFormat(req)
	if err != nil {
		return Prepared{}, err
	}
	dialect := format
	if dialect == "clash" {
		dialect = "mihomo"
	}
	loadFrame, err := s.selectFrame(dialect, ruleTemplate, req.Template)
	if err != nil {
		return Prepared{Format: format}, err
	}
	return Prepared{Subscriber: s, Format: format, request: req, frame: loadFrame}, nil
}

// RecheckSubscriptionAccess checks the current owner and account state while
// leaving the prepared selection and its permissions pinned to the old snapshot.
func (m *Mirror) RecheckSubscriptionAccess(p Prepared, now time.Time) error {
	m.mu.RLock()
	current, found := m.users[p.User.TokenSHA256]
	unavailable := m.fingerprint == "" || m.expiredLocked(m.clock.Now())
	m.mu.RUnlock()

	if unavailable {
		return ErrCatalogUnavailable
	}
	if !found || p.User.TokenSHA256 == "" || current.ID != p.User.ID {
		return fmt.Errorf("recheck subscription owner: %w", kernel.Refuse("NOT_FOUND", "Subscription not found"))
	}
	if current.RevokedAt != nil {
		return denied("REVOKED")
	}
	if err := p.SubscriptionAccess(); err != nil {
		return err
	}
	if err := subscriptionAccess(current); err != nil {
		return err
	}
	if (p.User.ExpireAt != nil && !p.User.ExpireAt.After(now)) ||
		(current.ExpireAt != nil && !current.ExpireAt.After(now)) {
		return denied("EXPIRED")
	}
	return nil
}

func (s Subscriber) SubscriptionAccess() error {
	return subscriptionAccess(s.User)
}

func subscriptionAccess(user contract.UserRecord) error {
	if user.RevokedAt != nil {
		return denied("REVOKED")
	}
	switch user.Status {
	case "active":
	case "expired":
		return denied("EXPIRED")
	case "limited":
		return denied("LIMITED")
	default:
		return denied("DISABLED")
	}
	return nil
}

func (p Prepared) Render(now time.Time) (string, error) {
	return p.RenderFile(now, nil)
}

// RenderFile calls generated once the account and its endpoints have been resolved.
// This is where a client fetch enters request history, including later format refusals.
func (p Prepared) RenderFile(now time.Time, generated func()) (string, error) {
	s, req, format, loadFrame := p.Subscriber, p.request, p.Format, p.frame
	if format == "clash" {
		format = "mihomo"
	}
	if err := s.SubscriptionAccess(); err != nil {
		return "", err
	}
	var err error
	if req.Format == "" && strings.Contains(strings.ToLower(req.Accept), "text/html") {
		return "", fmt.Errorf("%w: html", ErrDirectUnsupported)
	}
	config := templateType(format) != ""
	if extendedFormat(format) && (s.policy == nil || !s.policy.extendedFrames) {
		return "", ErrConfigUnavailable
	}
	clientFile := additionalFormat(format)
	if clientFile && (s.settings == nil || s.settings.Full == nil || !s.settings.Full.ClientFormats) {
		return "", fmt.Errorf("%w: %s", ErrConfigUnavailable, format)
	}
	if !config && !clientFile && format != "raw" && format != "plain" {
		return "", fmt.Errorf("%w: %s", ErrDirectUnsupported, format)
	}
	var frame *render.ConfigFrame
	if loadFrame != nil {
		frame, err = loadFrame()
		if err != nil {
			return "", err
		}
	}
	if s.hosts == nil {
		return "", ErrCatalogUnavailable
	}
	namedTunnel := req.Node != nil && (format == "wgconf" || format == "amneziavpn")
	rowFormat := format
	if len(req.Protocols) > 0 {
		// Even a format-disabled host contributes to available protocols.
		// A legacy opaque endpoint cannot supply that information.
		rowFormat = ""
	}
	rows, err := s.subscriptionRows(now, rowFormat, frame.IncludesHidden(), namedTunnel, req.TopN, req.ClientCountry)
	if err != nil {
		return "", err
	}
	if generated != nil {
		generated()
	}
	var opts render.ConfigOptions
	if config || format == "xkeen" {
		var err error
		opts, err = s.configOptions(format, req, frame)
		opts.Frame, opts.Bundle = frame, req.Bundle
		if err != nil {
			return "", err
		}
	}
	rows, narrowing := narrowProtocols(rows, p.Format, req.Protocols)
	if clientFile {
		return s.additionalBody(rows, format, req, opts, narrowing)
	}
	if config {
		return s.buildConfig(rows, format, opts, showsDescription(req.UserAgent), narrowing)
	}
	uris, err := s.lineURIs(rows, format, strings.HasPrefix(req.UserAgent, "Happ/"))
	if err != nil {
		return "", err
	}
	if narrowing != nil && len(uris) == 0 {
		return "", narrowing
	}
	if format == "plain" {
		return render.PlainList(uris), nil
	}
	return strings.Join(uris, "\n"), nil
}

type indexedHost struct {
	snapshot.DirectHost
	publicJSON map[string]json.RawMessage // Validated once per catalog, shared by this host's cascade rows.
	ordinal    int                        // Producer order: node creation, binding port, then host priority.
}

func (h *indexedHost) direct() bool {
	if h.Extra != nil {
		switch h.Extra.Kind {
		case "vmess", "socks", "http", "tuic", "anytls", "mieru", "naive", "mtproto", "shadowtls", "amneziawg", "awg-pending", "skip":
			return true
		default:
			return false
		}
	}
	return h.Shadowsocks != nil || h.Hysteria != nil || h.Kind == "vless" || h.Kind == "trojan" || h.Kind == "cascade-vless" || h.Kind == "cascade-trojan"
}

func (s Subscriber) hasEndpoint(h *indexedHost, deferAWGPeer bool) (bool, error) {
	if !h.direct() {
		return false, ErrDirectUnsupported
	}
	if h.Hysteria != nil {
		return true, nil
	}
	c := s.User.Credentials
	if h.Extra != nil {
		switch h.Extra.Kind {
		case "skip":
			return false, nil
		case "mtproto":
			return true, nil
		case "naive":
			return c.NaivePassword != "", nil
		case "amneziawg", "awg-pending":
			if c.AmneziawgPrivateKey == "" {
				return false, nil
			}
			if deferAWGPeer {
				return true, nil
			}
			_, prepared := s.awgPeers[awgPeerKey{s.User.ID, h.ProfileID}]
			if h.Extra.Kind == "awg-pending" || !prepared {
				return false, ErrAWGProvisioning
			}
			return true, nil
		}
	}
	return c.XrayUUID != "", nil
}

func (h *indexedHost) visible(format string) bool { return h.servesHost(format, false) }

func (h *indexedHost) servesHost(format string, includeHidden bool) bool {
	if h.Hidden && !includeHidden {
		return false
	}
	switch format {
	case "raw":
		return !h.RawDisabled
	case "plain":
		return !h.PlainDisabled
	case "singbox":
		return h.Full == nil || !h.Full.SingboxDisabled
	case "mihomo":
		return h.Full == nil || !h.Full.MihomoDisabled
	case "stash":
		return h.Full == nil || !h.Full.StashDisabled
	case "clash-legacy":
		return h.Full == nil || !h.Full.ClashLegacyDisabled
	case "xrayjson":
		return h.Full == nil || !h.Full.XrayJSONDisabled
	case "xrayjson-array":
		return h.Full == nil || !h.Full.XrayJSONArrayDisabled
	}
	return additionalFormat(format) && (h.Full == nil || h.Full.ClientFormatBlocks == nil || !slices.Contains(*h.Full.ClientFormatBlocks, format))
}

func (h *indexedHost) uri(user contract.UserRecord, name string) string {
	link := h.Link
	credentials := user.Credentials
	var uri string
	switch {
	case h.Extra != nil:
		opts := h.Extra
		switch opts.Kind {
		case "vmess":
			link.Name, link.UUID = name, credentials.XrayUUID
			return render.VMessLink(link, opts.XHTTPMode)
		case "socks", "http":
			uri = render.PlainProxyLink(opts.Kind, user.Username, credentials.XrayUUID, link.Host, link.Port, link.Name)
		case "tuic":
			uri = (render.TUICOptions{ServerName: opts.ServerName, CongestionControl: opts.CongestionControl}).URI(link.Host, link.Port, credentials.XrayUUID, link.Name)
		case "anytls":
			uri = (render.AnyTLSOptions{ServerName: opts.ServerName}).URI(link.Host, link.Port, credentials.XrayUUID, link.Name)
		case "mieru":
			uri = (render.MieruOptions{MTU: opts.MTU, MTUText: opts.MTUText}).URI(link.Host, link.Port, user.Username, credentials.XrayUUID, link.Name)
		case "naive":
			uri = render.NaiveURI(link.Host, link.Port, user.Username, credentials.NaivePassword, link.Name)
		case "mtproto":
			uri = render.MTProtoURI(link.Host, link.Port, render.MTProtoSecret(h.BindingID, opts.Domain))
		default:
			return "" // ShadowTLS and AmneziaWG have no share URI.
		}
	case h.Shadowsocks != nil:
		uri = h.Shadowsocks.URI(credentials.XrayUUID, link.Host, link.Port, link.Name)
	case h.Hysteria != nil:
		uri = h.Hysteria.URI(link.Host, link.Port, credentials.HysteriaPassword, link.Name)
	default:
		switch link.NetworkName() {
		case "", "raw", "tcp", "ws", "httpupgrade", "grpc", "xhttp", "xhttp-mode", "kcp":
		default:
			return ""
		}
		if h.Kind == "trojan" || h.Kind == "cascade-trojan" {
			link.Password = credentials.XrayUUID
			uri = render.TrojanLink(link)
		} else {
			link.UUID = credentials.XrayUUID
			uri = render.VLESSLink(link)
		}
	}
	if name != link.Name {
		return render.WithRemark(uri, name)
	}
	return uri
}

func (s Subscriber) eligibleHosts(now time.Time) []*indexedHost {
	return s.selectHosts(now, s.productAllowsHost)
}

func (s Subscriber) selectHosts(now time.Time, allows func(*indexedHost, []string, time.Time) bool) []*indexedHost {
	cutoff := now.Truncate(time.Millisecond).Add(-90 * time.Second)
	var hosts []*indexedHost
	seenProfiles := make(map[string]bool)
	for _, squad := range s.memberships {
		for profile := range s.grants[squad].profiles {
			if seenProfiles[profile] {
				continue
			}
			seenProfiles[profile] = true
			for i := range s.hosts[profile] {
				h := &s.hosts[profile][i]
				// A separately issued device has no legacy endpoint. Its
				// node must not spend a top-N slot ahead of a usable host.
				if h.Extra != nil && (h.Extra.Kind == "amneziawg" || h.Extra.Kind == "awg-pending") &&
					s.deviceOnlyAWG[awgPeerKey{s.User.ID, h.ProfileID}] {
					continue
				}
				if h.UnreachableSince != nil && !h.UnreachableSince.After(cutoff) {
					continue
				}
				if groups := s.reachingSquads(h); len(groups) > 0 && allows(h, groups, now) {
					hosts = append(hosts, h)
				}
			}
		}
	}
	return hosts
}

// A chain-only HY2/AWG entry disappears for squads that switched off its
// cascade. Apply this gate before a binding can consume a slot in the pool.
func (s Subscriber) reachingSquads(h *indexedHost) []string {
	groups := s.HostGrantingSquads(h.ProfileID, h.ID)
	if h.ChainGate == "" {
		return groups
	}
	access := s.routes.plans[h.ChainGate].access
	return slices.DeleteFunc(groups, func(group string) bool {
		a := access[group]
		return a != nil && a.off
	})
}

// The catalog and grants are swapped under the same lock. A returned Subscriber
// retains only immutable data from that build while later requests see the new one.
func directIndex(candidates []snapshot.DirectHost, routes *cascadeIndex) map[string][]indexedHost {
	if candidates == nil {
		return nil
	}
	index := make(map[string][]indexedHost)
	for ordinal, host := range candidates {
		host.AWG = host.AWG.Clone()
		host.Full = cloneFullHost(host.Full)
		host.Extra = clonePtr(host.Extra)
		if host.Extra != nil {
			if host.Extra.Kind == "mieru-scalar" {
				host.Extra.Kind = "mieru"
			}
			host.Extra.XHTTPMode = clonePtr(host.Extra.XHTTPMode)
			host.CascadeID = host.Extra.EntryCascadeID
		}
		host.Shadowsocks = clonePtr(host.Shadowsocks)
		host.Hysteria = clonePtr(host.Hysteria)
		awg := host.Extra != nil && (host.Extra.Kind == "amneziawg" || host.Extra.Kind == "awg-pending")
		if host.ChainGate != "" && (host.Hysteria != nil || awg) {
			// The off gate filters memberships before ranking. Every remaining
			// host of this inbound therefore shows the same chain label.
			if label := routes.plans[host.ChainGate].hysteriaLabel(); label != "" {
				host.Link.Name = label
			}
		}
		if awg && host.Extra.AWG3 {
			host.Link.Name += " · 3.1"
		}
		host.UnreachableSince = clonePtr(host.UnreachableSince)
		host.Link.Network = clonePtr(host.Link.Network)
		host.Link.Flow = clonePtr(host.Link.Flow)
		host.Link.Fingerprint = clonePtr(host.Link.Fingerprint)
		host.Link.ALPN = append([]string(nil), host.Link.ALPN...)
		indexed := indexedHost{DirectHost: host, ordinal: ordinal}
		if host.Full != nil {
			indexed.publicJSON = host.JSONEndpointFields()
			host.Full.PublicJSON = nil // the parsed projection owns its immutable values
		}
		index[host.ProfileID] = append(index[host.ProfileID], indexed)
	}
	return index
}
