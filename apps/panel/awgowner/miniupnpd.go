package awgowner

import (
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/awgprofile"
)

// RouterNetwork is supplied locally by the dedicated IPv4 router.
// LAN is the router address with its prefix. Client is one trusted LAN host.
type RouterNetwork struct {
	Tunnel, Inside string
	Peer, Client   netip.Addr
	LAN            netip.Prefix
}

// RouterPlan targets miniupnpd 2.3.4 with the nftables backend, in its own
// router namespace. Install Firewall atomically in UTC before starting the
// daemon. Apply Withdraw first on revoke, then stop the daemon and drain.
// Do not remove the guard while an old connection could still be forwarded.
type RouterPlan struct {
	Config     string    `json:"-"`
	Firewall   string    `json:"-"`
	Withdraw   string    `json:"-"`
	ValidUntil time.Time `json:"-"`
}

func (RouterPlan) String() string     { return "[private miniupnpd plan]" }
func (p RouterPlan) GoString() string { return p.String() }

var insideName = regexp.MustCompile("^[a-z][a-z0-9_-]{0,14}$")

func (n RouterNetwork) valid() bool {
	if (n.Tunnel != "awg0" && n.Tunnel != "awg3") || !insideName.MatchString(n.Inside) || n.Inside == "lo" || n.Inside == "awg0" || n.Inside == "awg3" ||
		!n.Peer.Is4() || !n.Peer.IsPrivate() || !n.Client.Is4() || !n.Client.IsPrivate() || !n.LAN.IsValid() || !n.LAN.Addr().Is4() || !n.LAN.Addr().IsPrivate() ||
		n.LAN.Bits() < 8 || n.LAN.Bits() > 30 || n.LAN.Contains(n.Peer) || !n.LAN.Contains(n.Client) || n.LAN.Addr() == n.Client {
		return false
	}
	base := n.LAN.Masked().Addr()
	if !base.IsPrivate() || base.As4()[0] == 172 && n.LAN.Bits() < 12 || base.As4()[0] == 192 && n.LAN.Bits() < 16 {
		return false
	}
	// Both endpoints must be unicast host addresses, not the subnet or broadcast.
	for _, ip := range []netip.Addr{n.LAN.Addr(), n.Client} {
		if ip == base || !n.LAN.Contains(ip.Next()) {
			return false
		}
	}
	return true
}

// MiniUPnPD consumes the same approval as MiniUPnP. Stock permission lines
// have no protocol selector; require both protocols for each advertised port.
// The daemon must see the advertised number on its WAN side as well.
func (r Result) MiniUPnPD(n RouterNetwork) (RouterPlan, error) {
	if r.ports == nil || !n.valid() {
		return RouterPlan{}, ErrInvalid
	}
	p := r.ports.reply
	if (p.Generation == 1 && n.Tunnel != "awg0") || (p.Generation == 3 && n.Tunnel != "awg3") {
		return RouterPlan{}, ErrInvalid
	}
	plan, err := miniPlan(p, n, time.Now())
	if err != nil {
		return RouterPlan{}, err
	}
	if _, err = r.MiniUPnP(); err != nil {
		return RouterPlan{}, err
	}
	return plan, nil
}

func miniPlan(p awgprofile.PortReply, n RouterNetwork, now time.Time) (RouterPlan, error) {
	if !p.ValidAt(now) || !n.valid() {
		return RouterPlan{}, ErrInvalid
	}
	var tcp, udp []uint16
	for _, m := range p.Ranges {
		if m.First != m.PeerFirst || m.First < 1024 {
			return RouterPlan{}, ErrInvalid
		}
		// Explicit individual permissions avoid the cross product of two ranges.
		for v := int(m.First); v <= int(m.Last); v++ {
			if v == 1900 || v == 5351 || v == 5000 {
				return RouterPlan{}, ErrInvalid
			}
			if m.Transport == "tcp" {
				tcp = append(tcp, uint16(v))
			} else {
				udp = append(udp, uint16(v))
			}
		}
	}
	if len(tcp) == 0 || !slices.Equal(tcp, udp) {
		return RouterPlan{}, ErrInvalid
	}
	var config strings.Builder
	fmt.Fprintf(&config, "ext_ifname=%s\next_ip=%s\nlistening_ip=%s\n", n.Tunnel, p.ExternalIP, n.Inside)
	config.WriteString("http_port=5000\nipv6_disable=yes\nenable_pcp_pmp=yes\nenable_upnp=yes\nsecure_mode=yes\nupnp_table_name=ice_router\nupnp_nat_table_name=ice_router\n")
	var ports, pairs []string
	for _, v := range tcp {
		fmt.Fprintf(&config, "allow %d %s/32 %d\n", v, n.Client, v)
		ports = append(ports, fmt.Sprint(v))
		pairs = append(pairs, fmt.Sprintf("%d . %d", v, v))
	}
	config.WriteString("deny 0-65535 0.0.0.0/0 0-65535\n")
	until := time.Unix(p.ValidUntil, 0).UTC()
	ttl := until.Sub(now).Milliseconds()
	if ttl < 1 {
		return RouterPlan{}, ErrApproval
	}
	gate := fmt.Sprintf("live_%x", p.OperationID[:])
	rules := fmt.Sprintf(`create table inet ice_router
add set inet ice_router %[1]s { type ipv4_addr; flags timeout; }
add element inet ice_router %[1]s { %[2]s timeout %[3]dms }
add set inet ice_router ports { type inet_service; elements = { %[4]s }; }
add set inet ice_router pairs { type inet_service . inet_service; elements = { %[10]s }; }
add chain inet ice_router management { type filter hook input priority -20; policy accept; }
add chain inet ice_router trusted
add rule inet ice_router management udp dport { 1900, 5351 } jump trusted
add rule inet ice_router management tcp dport 5000 jump trusted
add rule inet ice_router trusted iifname "%[5]s" ip saddr @%[1]s ip daddr %[6]s meta time < "%[7]s" counter accept
add rule inet ice_router trusted iifname "%[5]s" ip saddr @%[1]s ip daddr 239.255.255.250 udp dport 1900 meta time < "%[7]s" counter accept
add rule inet ice_router trusted counter drop
add chain inet ice_router miniupnpd
add chain inet ice_router prerouting_miniupnpd
add chain inet ice_router postrouting_miniupnpd
add chain inet ice_router nat_in { type nat hook prerouting priority dstnat; policy accept; }
add rule inet ice_router nat_in iifname "%[8]s" ip daddr %[9]s meta l4proto { tcp, udp } th dport @ports jump prerouting_miniupnpd
add chain inet ice_router forward { type filter hook forward priority -20; policy drop; }
add rule inet ice_router forward iifname "%[8]s" oifname "%[5]s" ct status dnat ct direction original ip daddr @%[1]s meta l4proto { tcp, udp } ct original ip daddr %[9]s ct original proto-dst . th dport @pairs meta time < "%[7]s" counter jump miniupnpd
add rule inet ice_router forward iifname "%[5]s" oifname "%[8]s" ct status dnat ct direction reply ip saddr @%[1]s meta l4proto { tcp, udp } ct original ip daddr %[9]s ct original proto-dst . th sport @pairs meta time < "%[7]s" counter accept
add rule inet ice_router forward counter drop
`, gate, n.Client, ttl, strings.Join(ports, ", "), n.Inside, n.LAN.Addr(), until.Format("2006-01-02 15:04:05"), n.Tunnel, n.Peer, strings.Join(pairs, ", "))
	return RouterPlan{Config: config.String(), Firewall: rules, Withdraw: "flush set inet ice_router " + gate + "\n", ValidUntil: until}, nil
}
