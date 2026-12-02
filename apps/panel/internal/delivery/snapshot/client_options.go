package snapshot

import (
	"encoding/json"
	"math"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot/sqlcgen"
)

// projectClientOptions leaves the v1 linkKind unsupported. A malformed profile
// remains an unknown candidate for its subscribers; independent grants still sync.
func projectClientOptions(h *DirectHost, r sqlcgen.DirectCandidatesRow) {
	opt := render.ClientLinkOptions{Kind: r.Protocol}
	switch r.Protocol {
	case "xray":
		opt.Kind = r.Subprotocol
		switch r.Subprotocol {
		case "socks", "http":
			// Login/password proxies never carry an entry route.
		case "vmess":
			var link render.RealityLink
			var mode struct{ XHTTPMode *string }
			if json.Unmarshal(r.Options, &link) != nil || json.Unmarshal(r.Options, &mode) != nil {
				return
			}
			link.XHTTPMode = "" // Presence is significant even for the empty string.
			opt.XHTTPMode, opt.EntryCascadeID = mode.XHTTPMode, r.EntryCascadeID
			h.Link = link
		default:
			// Fastify skips a stored subprotocol outside its transport table.
			opt.Kind = "skip"
		}
	case "shadowtls":
		// No share URI, but still counted for naming and subscription headers.
	case "naive":
		var fields struct{ Hostname string }
		if json.Unmarshal(r.Options, &fields) != nil || len(fields.Hostname) > 255 {
			return
		}
		// SQL exposes the profile hostname only without a host-level override.
		h.Link.Host = fields.Hostname
	case "tuic", "anytls":
		if json.Unmarshal(r.Options, &opt) != nil || len(opt.ServerName) > 253 || len(opt.CongestionControl) > 32 {
			return
		}
		if opt.ServerName == "" {
			opt.ServerName = "www.bing.com"
		}
		if r.Protocol == "tuic" && opt.CongestionControl == "" {
			opt.CongestionControl = "bbr"
		}
	case "mtproto":
		var fields struct{ Domain *string }
		if json.Unmarshal(r.Options, &fields) != nil || fields.Domain == nil || len(*fields.Domain) > 253 {
			return
		}
		opt.Domain = *fields.Domain
	case "mieru":
		var fields struct{ MTU float64 }
		if json.Unmarshal(r.Options, &fields) != nil || math.Abs(fields.MTU) > 1<<53-1 || float64(int(fields.MTU)) != fields.MTU {
			return
		}
		opt.MTU = int(fields.MTU)
	case "amneziawg":
		if json.Unmarshal(r.Options, &opt) != nil {
			return
		}
		if opt.Kind != "amneziawg" {
			opt.AWG3 = false
		}
	default:
		return
	}
	h.Extra = &opt
}
