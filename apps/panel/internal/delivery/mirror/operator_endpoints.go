package mirror

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/contract"
)

// subscriptionRows is the ordered result of generateSubscription, including
// hidden hosts. Individual file formats apply their visibility filters later.
func (s Subscriber) subscriptionRows(now time.Time, format string, includeHidden, deferAWGPeer bool, topN int, country string) ([]subscriptionLine, error) {
	return s.rowsForHosts(s.eligibleHosts(now), format, includeHidden, deferAWGPeer, topN, country)
}

func (s Subscriber) rowsForHosts(hosts []*indexedHost, format string, includeHidden, deferAWGPeer bool, topN int, country string) ([]subscriptionLine, error) {
	if len(hosts) > 1 {
		if s.settings == nil {
			return nil, ErrDirectUnsupported
		}
		// Another adapter may affect selection or labels even
		// when its host is hidden. Do not publish a partial subscription.
		for _, h := range hosts {
			if h.BindingID == "" || h.NodeID == "" {
				return nil, ErrDirectUnsupported
			}
		}
		slices.SortFunc(hosts, func(a, b *indexedHost) int { return a.ordinal - b.ordinal })
		hosts = topNDirectHosts(hosts, topN, country)
		hosts = orderDirectHosts(hosts, s.User.ID, s.settings.EntryPoolSize)
	}
	if len(hosts) == 1 && !hosts[0].direct() {
		if format == "" || hosts[0].servesHost(format, includeHidden) {
			return nil, ErrDirectUnsupported
		}
		hosts = nil
	}
	// Retain the selected bindings for entry ACLs even when credentials, peer
	// state or the protocol prevent an endpoint from appearing in the list.
	selected := hosts
	hosts = make([]*indexedHost, 0, len(selected))
	bindingCounts := make(map[string]int)
	// A named tunnel is downloaded from its own prepared peer. Other granted
	// profiles still participate in pool selection and label disambiguation.
	for _, h := range selected {
		bindingCounts[h.BindingID]++
		ok, err := s.hasEndpoint(h, deferAWGPeer)
		if err != nil {
			return nil, err
		}
		if ok {
			hosts = append(hosts, h)
		}
	}
	names := directNames(hosts, bindingCounts)
	return s.expandedRows(selected, hosts, bindingCounts, names)
}

// OperatorEndpoints is the copy list for an authorized operator. It has no
// client UA, format filter or per-node link deduplication.
func (s Subscriber) OperatorEndpoints(at time.Time, subscriptionURL string) (contract.EndpointList, error) {
	if err := s.SubscriptionAccess(); err != nil {
		return contract.EndpointList{}, err
	}
	if s.hosts == nil || s.settings == nil || s.settings.Full == nil || !s.settings.Full.JSONCatalog {
		return contract.EndpointList{}, s.operatorCatalogError(ErrCatalogUnavailable)
	}
	rows, err := s.subscriptionRows(at, "", true, false, 0, "")
	if err != nil {
		return contract.EndpointList{}, s.operatorCatalogError(err)
	}
	out := contract.EndpointList{Endpoints: make([]contract.OperatorEndpoint, 0, len(rows))}
	for _, row := range rows {
		h := row.host
		kind := strings.TrimPrefix(h.Kind, "cascade-")
		switch {
		case h.Extra != nil:
			kind = h.Extra.Kind
		case h.Hysteria != nil:
			kind = "hysteria"
		case h.Shadowsocks != nil:
			kind = "shadowsocks"
		}
		var engine *string
		if h.ID == "" || h.NodeID == "" || json.Unmarshal(h.publicJSON["engine"], &engine) != nil || engine == nil {
			return contract.EndpointList{}, s.operatorCatalogError(ErrConfigUnavailable)
		}
		e := contract.OperatorEndpoint{Protocol: kind, Engine: *engine, Label: row.name, NodeID: h.NodeID, Host: h.Link.Host, Port: h.Link.Port}
		switch kind {
		case "socks", "http", "vless", "vmess", "trojan":
			e.Protocol, e.Subprotocol = "xray", kind
		case "amneziawg":
			// The file selector uses the stable identity of the host, including
			// when separate generations live on the same node.
			if subscriptionURL == "" {
				return contract.EndpointList{}, s.operatorCatalogError(ErrConfigUnavailable)
			}
			separator := "?"
			if strings.Contains(subscriptionURL, "?") {
				separator = "&"
			}
			e.URI = subscriptionURL + separator + "format=wgconf&node=" + endpointID(h.ID)
		}
		if kind != "amneziawg" {
			e.URI = h.uri(s.User, row.name)
			if row.route != nil {
				e.URI = taggedLink(e.URI, s.User.Credentials.XrayUUID, row.name, row.route.tag)
			}
		}
		out.Endpoints = append(out.Endpoints, e)
	}
	return out, nil
}

func (s Subscriber) operatorCatalogError(err error) error {
	if s.productAccess == nil && (s.managedSeen == nil || !s.managedSeen.Load()) {
		return err
	}
	// The operator HTTP adapter can fall back to a legacy renderer for an
	// incomplete projection. That renderer cannot enforce product access.
	return fmt.Errorf("%w: %v", contract.ErrManagedOperatorCatalog, err)
}
