package mirror

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

func wrapRenderError(format string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("render %s: %w", format, err)
}

func additionalFormat(format string) bool {
	switch format {
	case "json", "wgconf", "amneziavpn", "xkeen", "outline", "surge", "quantumultx", "loon":
		return true
	}
	return false
}

func (h *indexedHost) clientDoor(format string) bool {
	if format == "json" {
		return true
	}
	if format == "xkeen" {
		return h.configDoor("xrayjson")
	}
	if h.Shadowsocks != nil {
		switch format {
		case "surge", "loon", "quantumultx":
			return true
		case "outline":
			return !strings.HasPrefix(h.Shadowsocks.Method, "2022-")
		}
		return false
	}
	if h.Hysteria != nil {
		return format == "surge" || format == "loon"
	}
	kind := strings.TrimPrefix(h.Kind, "cascade-")
	if h.Extra != nil {
		kind = h.Extra.Kind
	}
	switch kind {
	case "amneziawg", "awg-pending":
		return format == "wgconf" || format == "amneziavpn"
	case "vmess":
		return format == "surge" || format == "loon" || format == "quantumultx"
	case "trojan":
		if format == "surge" {
			return h.Link.SecurityLayer == "tls" || h.Link.SecurityLayer == "none"
		}
		return format == "loon" || format == "quantumultx"
	case "vless":
		return format == "loon" || format == "quantumultx"
	}
	return false
}

// A single-server download accepts the stable host-based ID first, then a label.
// Both the chosen server and the list in a refusal must be visible to this user.
func endpointID(hostID string) string {
	digest := sha256.Sum256([]byte(hostID))
	return hex.EncodeToString(digest[:4])
}

func matchesServer(row subscriptionLine, node string) bool {
	return endpointID(row.host.ID) == node
}

func selectServer(rows []subscriptionLine, node string) []subscriptionLine {
	if node == "" {
		return rows[:min(1, len(rows))]
	}
	for i, row := range rows {
		if matchesServer(row, node) {
			return rows[i : i+1]
		}
	}
	for i, row := range rows {
		if row.name == node {
			return rows[i : i+1]
		}
	}
	return nil
}

func quoteNode(name string) string {
	encoded, _ := httpjson.Marshal(name)
	return render.PublicJSONText(string(encoded))
}

func nodeRefusal(format, protocol, node string, rows []subscriptionLine, exists bool) error {
	names := []string{}
	var quoted []string
	seen := make(map[string]bool)
	for _, row := range rows {
		if !seen[row.name] {
			seen[row.name] = true
			names = append(names, row.name)
			quoted = append(quoted, quoteNode(row.name))
		}
	}
	choices := "it has none"
	if len(names) > 0 {
		choices = "it has: " + strings.Join(quoted, ", ")
	}
	message := "this subscription has no " + protocol + " server named " + quoteNode(node) + "; for the " + format + " format " + choices
	if exists {
		message = "the " + format + " format cannot carry the server " + quoteNode(node) + "; for this format " + choices
	}
	return &kernel.Refusal{Code: "SUBSCRIPTION_NODE_UNKNOWN", Message: message, Fields: map[string]any{"node": node, "nodes": names}}
}

func (s Subscriber) additionalBody(rows []subscriptionLine, format string, req ClientRequest, opts render.ConfigOptions, narrowing *ProtocolEmpty) (string, error) {
	served := make([]subscriptionLine, 0, len(rows))
	excluded := false
	for _, row := range rows {
		h := row.host
		if h.Hidden {
			continue
		}
		if h.Full == nil || h.Full.ClientFormatBlocks == nil {
			return "", ErrConfigUnavailable
		}
		if slices.Contains(*h.Full.ClientFormatBlocks, format) {
			continue
		}
		if h.clientDoor(format) {
			served = append(served, row)
		} else if format == "outline" && h.Shadowsocks != nil && req.Node != nil {
			excluded = excluded || matchesServer(row, *req.Node) || row.name == *req.Node
		}
	}
	if narrowing != nil && len(served) == 0 {
		return "", narrowing
	}
	switch format {
	case "json":
		return s.jsonBody(served, showsDescription(req.UserAgent))
	case "outline", "wgconf", "amneziavpn":
		node := ""
		if req.Node != nil {
			node = *req.Node
		}
		selected := selectServer(served, node)
		if narrowing != nil && len(selected) == 0 {
			return "", narrowing
		}
		if node != "" && len(selected) == 0 {
			protocol := "amneziawg"
			if format == "outline" {
				protocol = "shadowsocks"
			}
			return "", nodeRefusal(format, protocol, node, served, excluded)
		}
		served = selected
		if format != "outline" {
			return narrowing.checkFile(s.awgBody(served, format, ""))
		}
	}
	endpoints := make([]render.ConfigEndpoint, 0, len(served))
	for _, row := range served {
		e, err := s.configEndpoint(row)
		if err != nil {
			return "", err
		}
		if format == "xkeen" && e.Link.Fingerprint == nil {
			e.Link.Fingerprint = new(string)
		}
		if format == "surge" && e.Protocol == "hysteria" && row.host.Full.SurgeHoppingUnavailable {
			return "", ErrConfigUnavailable
		}
		endpoints = append(endpoints, e)
	}
	switch format {
	case "xkeen":
		body, err := render.BuildXKeen(endpoints, opts)
		return body, wrapRenderError("xkeen", err)
	case "outline":
		return narrowing.checkFile(render.BuildOutline(endpoints, ""))
	case "surge":
		body, err := render.BuildSurge(endpoints)
		return body, wrapRenderError("surge", err)
	case "loon":
		body, err := render.BuildLoon(endpoints)
		return body, wrapRenderError("loon", err)
	case "quantumultx":
		body, err := render.BuildQuantumultX(endpoints)
		return body, wrapRenderError("quantumultx", err)
	}
	return "", ErrDirectUnsupported
}
