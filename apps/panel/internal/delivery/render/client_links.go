package render

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

// TUICOptions and AnyTLSOptions hold the merged profile/binding settings used in client links.
type TUICOptions struct {
	ServerName        string `json:"serverName,omitempty"`
	CongestionControl string `json:"congestionControl,omitempty"`
}

type AnyTLSOptions struct {
	ServerName string `json:"serverName,omitempty"`
}

func subscriptionSNI(name string) string {
	if name == "" {
		return "www.bing.com"
	}
	return name
}

// The node receives this same protocol-specific password, derived from the subscriber UUID.
func DerivedPassword(uuid, protocol string) string {
	return kernel.DerivedProtocolPassword(uuid, protocol)
}

func optionalFragment(name string) string {
	if name == "" {
		return ""
	}
	return "#" + EncodeURIComponent(name)
}

func (o TUICOptions) URI(host string, port int, xrayUUID, name string) string {
	control := o.CongestionControl
	if control == "" {
		control = "bbr"
	}
	p := newParams("sni", subscriptionSNI(o.ServerName), "congestion_control", control,
		"alpn", "h3", "udp_relay_mode", "native", "allow_insecure", "1")
	auth := EncodeURIComponent(xrayUUID) + ":" + DerivedPassword(xrayUUID, "tuic")
	return "tuic://" + auth + "@" + hostPort(host, port) + "?" + p.String() + optionalFragment(name)
}

func (o AnyTLSOptions) URI(host string, port int, xrayUUID, name string) string {
	p := newParams("sni", subscriptionSNI(o.ServerName), "insecure", "1")
	return "anytls://" + DerivedPassword(xrayUUID, "anytls") + "@" + hostPort(host, port) + "?" + p.String() + optionalFragment(name)
}

type MieruOptions struct {
	MTU     int    `json:"mtu,omitempty"`
	MTUText string `json:"mtuText,omitempty"`
}

// URI emits the Mieru pseudo-link used in raw and plain subscriptions.
func (o MieruOptions) URI(host string, port int, username, xrayUUID, name string) string {
	p := newParams()
	if o.MTUText != "" {
		p.set("mtu", o.MTUText)
	} else if o.MTU != 0 {
		p.set("mtu", strconv.Itoa(o.MTU))
	}
	p.set("user", username)
	return "mieru://" + EncodeURIComponent(xrayUUID) + "@" + hostPort(host, port) + "?" + p.String() + "#" + EncodeURIComponent(name)
}

// NaiveURI receives the effective address (host override, then profile hostname, then public host).
func NaiveURI(host string, port int, username, naivePassword, name string) string {
	auth := EncodeURIComponent(username) + ":" + EncodeURIComponent(naivePassword)
	return "naive+https://" + auth + "@" + hostPort(host, port) + "?padding=true#" + EncodeURIComponent(name)
}

// MTProtoSecret derives the client secret shared by the subscribers assigned to this binding.
func MTProtoSecret(bindingID, domain string) string {
	sum := sha256.Sum256([]byte(bindingID + ":" + domain))
	return "ee" + hex.EncodeToString(sum[:16]) + hex.EncodeToString([]byte(domain))
}

// MTProtoURI is Telegram's native link; the share-link builder leaves it fragment-free.
func MTProtoURI(host string, port int, secret string) string {
	p := newParams("server", host, "port", strconv.Itoa(port), "secret", secret)
	return "tg://proxy?" + p.String()
}
