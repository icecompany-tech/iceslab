package chainconfig

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract/linkmaterial"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

const greSS2022Method = linkmaterial.GRESS2022Method

func validateGRELinkCred(c LinkCred) error {
	switch c.Protocol {
	case "shadowsocks":
		if c.Method != greSS2022Method {
			return fmt.Errorf("chain: GRE drawing requires SS2022-256 or a multi-protocol credential")
		}
		if _, _, err := greServerUser(c); err != nil {
			return fmt.Errorf("chain: invalid GRE SS2022 credential: %w", err)
		}
	case "vless":
		if c.Underlay != "gre" || c.UUID == "" || c.TLS == nil || c.Reality != nil {
			return fmt.Errorf("chain: GRE VLESS requires cred.UUID and pinned cred.TLS without REALITY")
		}
	case "hy2":
		if c.AuthPassword == "" || c.ObfsPassword == "" || c.TLS == nil {
			return fmt.Errorf("chain: GRE Hysteria 2 requires credentials and pinned TLS")
		}
	case "tuic":
		if c.UUID == "" || c.Password == "" || c.TLS == nil {
			return fmt.Errorf("chain: GRE TUIC requires credentials and pinned TLS")
		}
	default:
		return fmt.Errorf("chain: unsupported GRE link protocol %s", c.Protocol)
	}
	return nil
}

func greServerUser(c LinkCred) (string, string, error) {
	server, user, ok := linkmaterial.GRESS2022Identities(c)
	if !ok {
		return "", "", fmt.Errorf("GRE SS2022 credential must contain distinct canonical 32-byte base64 server:user keys")
	}
	return server, user, nil
}

const (
	minGREMTU  = 1280
	maxGREMTU  = 1476
	maxGRESlot = 4095
)

// ValidateGREMaterial accepts only a complete, active allocation snapshot.
// The renderer may use its inner addresses and owned interface, but never its
// public outer addresses as chain dial/listen targets.
func ValidateGREMaterial(m wire.ChainGRETunnel, from, to uuid.UUID) error {
	if from == uuid.Nil || to == uuid.Nil || from == to {
		return fmt.Errorf("GRE endpoints are invalid")
	}
	link, err := uuid.Parse(m.LinkID)
	if err != nil || link == uuid.Nil || link.String() != m.LinkID {
		return fmt.Errorf("GRE link id is invalid")
	}
	revision, err := strconv.ParseInt(m.Revision, 10, 64)
	if err != nil || revision <= 0 || strconv.FormatInt(revision, 10) != m.Revision {
		return fmt.Errorf("GRE revision is invalid")
	}
	slotText, ok := strings.CutPrefix(m.Iface, "gre-l")
	slot, slotErr := strconv.Atoi(slotText)
	if !ok || slotErr != nil || slot < 1 || slot > maxGRESlot || strconv.Itoa(slot) != slotText {
		return fmt.Errorf("GRE interface is not owned: %q", m.Iface)
	}
	outerLocal, outerLocalErr := netip.ParseAddr(m.LocalOuter)
	outerPeer, outerPeerErr := netip.ParseAddr(m.RemoteOuter)
	if outerLocalErr != nil || outerPeerErr != nil || !outerLocal.Is4() || !outerPeer.Is4() ||
		!outerLocal.IsGlobalUnicast() || !outerPeer.IsGlobalUnicast() || outerLocal == outerPeer {
		return fmt.Errorf("GRE outer endpoints are invalid")
	}
	local, err := netip.ParsePrefix(m.LocalInnerCIDR)
	if err != nil || !local.Addr().Is4() || local.Bits() != 32 || !local.Addr().IsPrivate() {
		return fmt.Errorf("GRE local inner address is not private IPv4 /32")
	}
	peer, err := netip.ParseAddr(m.RemoteInner)
	if err != nil || !peer.Is4() || !peer.IsPrivate() || peer == local.Addr() {
		return fmt.Errorf("GRE remote inner address is not private IPv4")
	}
	if m.MTU < minGREMTU || m.MTU > maxGREMTU {
		return fmt.Errorf("GRE MTU is outside IPv4 bounds")
	}
	return nil
}

// GREInnerAddress returns the address the chain may bind or dial through GRE.
func GREInnerAddress(m wire.ChainGRETunnel, local bool) (string, error) {
	if local {
		prefix, err := netip.ParsePrefix(m.LocalInnerCIDR)
		if err != nil {
			return "", fmt.Errorf("GRE local inner address: %w", err)
		}
		return prefix.Addr().String(), nil
	}
	peer, err := netip.ParseAddr(m.RemoteInner)
	if err != nil {
		return "", fmt.Errorf("GRE remote inner address: %w", err)
	}
	return peer.String(), nil
}
