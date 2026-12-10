package mirror

import (
	"slices"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/contract"
)

// ProtocolEmpty is returned only for an explicit narrowing of a generated subscription.
// The HTTP route uses the format to choose between a comment and a JSON refusal.
type ProtocolEmpty struct {
	Format               string
	Protocols, Available []string
}

func (*ProtocolEmpty) Error() string {
	return "no subscription endpoint for the requested protocols and format"
}

func (h *indexedHost) endpointKind() string {
	switch {
	case h.Extra != nil:
		return h.Extra.Kind
	case h.Shadowsocks != nil:
		return "shadowsocks"
	case h.Hysteria != nil:
		return "hysteria"
	default:
		return strings.TrimPrefix(h.Kind, "cascade-")
	}
}

func protocolOf(kind string) string {
	switch kind {
	case "vless", "trojan", "vmess", "socks", "http":
		return "xray"
	case "awg-pending":
		return "amneziawg"
	default:
		return kind
	}
}

// Generated rows already reflect grants, cascade expansion, and display names.
// Available describes only visible endpoints, even for a frame that asks for hidden ones.
func narrowProtocols(rows []subscriptionLine, format string, asked []string) ([]subscriptionLine, *ProtocolEmpty) {
	if len(asked) == 0 {
		return rows, nil
	}
	have := make(map[string]bool)
	filtered := make([]subscriptionLine, 0, len(rows))
	for _, row := range rows {
		protocol := protocolOf(row.host.endpointKind())
		if !row.host.Hidden {
			have[protocol] = true
		}
		if slices.Contains(asked, protocol) {
			filtered = append(filtered, row)
		}
	}
	available := make([]string, 0, len(have))
	for _, protocol := range contract.ProtocolNames() {
		if have[protocol] {
			available = append(available, protocol)
		}
	}
	return filtered, &ProtocolEmpty{Format: format, Protocols: slices.Clone(asked), Available: available}
}

func (e *ProtocolEmpty) checkFile(body string, err error) (string, error) {
	if e != nil && err == nil && body == "" {
		return "", e
	}
	return body, err
}
