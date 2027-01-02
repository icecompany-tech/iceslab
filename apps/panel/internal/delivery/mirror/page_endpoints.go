package mirror

import (
	"slices"
	"strings"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/subpage"
)

// PageEndpoints builds the public page's client data from the pinned catalog.
// subURL is the page's canonical link, with protocol narrowing already applied.
// Like the browser branch in Fastify, this uses no template and records no fetch.
func (p Prepared) PageEndpoints(now time.Time, subURL string) (subpage.Endpoints, error) {
	if err := p.SubscriptionAccess(); err != nil {
		return subpage.Endpoints{}, err
	}
	if p.User.ExpireAt != nil && !p.User.ExpireAt.After(now) {
		return subpage.Endpoints{}, denied("EXPIRED")
	}
	if p.hosts == nil {
		return subpage.Endpoints{}, ErrCatalogUnavailable
	}
	rows, err := p.subscriptionRows(now, "", false, false, p.request.TopN, p.request.ClientCountry)
	if err != nil {
		return subpage.Endpoints{}, err
	}

	out := subpage.Endpoints{
		Protocols: []string{},
		ProtocolSwitch: &subpage.ProtocolSwitch{
			Available: []string{},
			Selected:  append([]string{}, p.request.Protocols...),
		},
		CarriedFormats: []string{},
	}
	available, selected := make(map[string]bool), make(map[string]bool)
	narrowed := make([]subscriptionLine, 0, len(rows))
	for _, row := range rows {
		if row.host.Hidden {
			continue
		}
		protocol := protocolOf(row.host.endpointKind())
		available[protocol] = true
		if len(p.request.Protocols) != 0 && !slices.Contains(p.request.Protocols, protocol) {
			continue
		}
		if row.host.Full == nil || row.host.Full.ClientFormatBlocks == nil {
			return subpage.Endpoints{}, ErrConfigUnavailable
		}
		// A legacy readiness marker without peer material cannot advertise a
		// downloadable AWG config, even when the page's own format blocks its QR.
		if protocol == "amneziawg" {
			if _, err := p.awgClient(row); err != nil {
				return subpage.Endpoints{}, err
			}
		}
		if !selected[protocol] {
			out.Protocols = append(out.Protocols, protocol)
			selected[protocol] = true
		}
		narrowed = append(narrowed, row)
	}
	for _, protocol := range contract.ProtocolNames() {
		if available[protocol] {
			out.ProtocolSwitch.Available = append(out.ProtocolSwitch.Available, protocol)
		}
	}
	for _, format := range contract.FormatNames() {
		if pageCarriesFormat(narrowed, format) {
			out.CarriedFormats = append(out.CarriedFormats, format)
		}
	}
	if err := p.pageProxyNodes(&out, narrowed, subURL); err != nil {
		return subpage.Endpoints{}, err
	}
	return out, nil
}

// The old page uses the format door table, before any transport filtering
// performed inside a file builder.
func pageCarriesFormat(rows []subscriptionLine, format string) bool {
	type doorKey struct{ kind, security, method string }
	missed := make(map[doorKey]bool)
	for _, row := range rows {
		h := row.host
		if !pageHostServes(h, format) {
			continue
		}
		key := doorKey{kind: h.endpointKind(), security: h.Link.SecurityLayer}
		var method *string
		if h.Shadowsocks != nil {
			method = &h.Shadowsocks.Method
			key.method = *method
		}
		if missed[key] {
			continue
		}
		if carried, _ := contract.FormatCarries(format, key.kind, key.security, method); carried {
			return true
		}
		missed[key] = true
	}
	return false
}

func pageHostServes(h *indexedHost, format string) bool {
	if format == "clash" {
		format = "mihomo"
	}
	return h.servesHost(format, false)
}

func (p Prepared) pageProxyNodes(out *subpage.Endpoints, rows []subscriptionLine, subURL string) error {
	seenAWG, seenMTProto, seenOutline := make(map[string]bool), make(map[string]bool), make(map[string]bool)
	for _, row := range rows {
		h := row.host
		kind := h.endpointKind()
		if kind == "shadowsocks" && !seenOutline[row.name] && pageHostServes(h, "outline") && h.clientDoor("outline") {
			seenOutline[row.name] = true
			if key := pageOutlineKey(subURL, endpointID(h.ID), row.name); key != "" {
				out.OutlineNodes = append(out.OutlineNodes, subpage.OutlineNode{NodeName: row.name, Key: key})
			}
		}
		if !pageHostServes(h, p.Format) {
			continue
		}
		switch kind {
		case "amneziawg":
			if seenAWG[row.name] {
				continue
			}
			seenAWG[row.name] = true
			node, err := p.pageAWGNode(row)
			if err != nil {
				return err
			}
			out.AWGNodes = append(out.AWGNodes, node)
		case "mtproto":
			if seenMTProto[row.name] {
				continue
			}
			seenMTProto[row.name] = true
			if uri := h.uri(p.User, row.name); uri != "" {
				base, _, _ := strings.Cut(uri, "#")
				tme := "https://t.me/proxy?" + strings.TrimPrefix(base, "tg://proxy?")
				out.MTProtoNodes = append(out.MTProtoNodes, subpage.MTProtoNode{NodeName: row.name, URI: uri, TmeURI: tme})
			}
		case "socks", "http":
			proxy := subpage.TelegramProxy{
				NodeName: row.name, Kind: kind, Host: h.Link.Host, Port: h.Link.Port,
				Username: p.User.Username, Password: p.User.Credentials.XrayUUID,
			}
			if kind == "socks" {
				proxy.TgURI = render.TelegramSocksURI(proxy.Host, proxy.Port, proxy.Username, proxy.Password)
			}
			out.TelegramProxies = append(out.TelegramProxies, proxy)
		}
	}
	return nil
}

func (p Prepared) pageAWGNode(row subscriptionLine) (subpage.AWGNode, error) {
	client, err := p.awgClient(row)
	if err != nil {
		return subpage.AWGNode{}, err
	}
	conf, err := client.WGConf()
	if err != nil {
		return subpage.AWGNode{}, ErrConfigUnavailable
	}
	key, err := client.VPNLink()
	if err != nil {
		return subpage.AWGNode{}, ErrConfigUnavailable
	}
	return subpage.AWGNode{
		NodeName: row.name, ID: endpointID(row.host.ID), Conf: conf, VPNKey: key, AWG3: client.Generation3,
	}, nil
}

func pageOutlineKey(subURL, id, label string) string {
	link, https := strings.CutPrefix(subURL, "https://")
	if !https {
		return ""
	}
	separator := "?"
	if strings.Contains(link, "?") {
		separator = "&"
	}
	return "ssconf://" + link + separator + "format=outline&node=" + id + "#" + render.EncodeURIComponent(label)
}
