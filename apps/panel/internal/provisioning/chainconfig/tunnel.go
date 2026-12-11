package chainconfig

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract/linkmaterial"
)

type TunnelEnd = linkmaterial.TunnelEnd
type Obfuscation = linkmaterial.Obfuscation
type TunnelCred = linkmaterial.TunnelCred

// Tunnel is a stored leg tunnel as the renderer takes it.
type Tunnel struct {
	FromNodeID string     `json:"fromNodeId"`
	ToNodeID   string     `json:"toNodeId"`
	Index      int        `json:"index"`
	Port       int        `json:"port"`
	Cred       TunnelCred `json:"cred"`
}

const maxLinkTunnels = 1000

// TunnelAddresses are the /30 of a tunnel and its two inner addresses, .1 dialling,
// .2 receiving (cascade-tunnel.ts:55-63).
func TunnelAddresses(index int) (network, from, to string, err error) {
	if index < 0 || index >= maxLinkTunnels {
		return "", "", "", fmt.Errorf("leg tunnel index %d is out of range", index)
	}
	net := "10.67." + strconv.Itoa(index/64)
	base := (index % 64) * 4
	return net + "." + strconv.Itoa(base) + "/30", net + "." + strconv.Itoa(base+1), net + "." + strconv.Itoa(base+2), nil
}

// TunnelConf is renderTunnelConf (cascade-tunnel.ts:275-307): the awg-quick config of
// one end, end "from" or "to"; peerHost is the receiving end's public host, for
// the dialling end.
func TunnelConf(t Tunnel, end, peerHost string) (string, error) {
	_, from, to, err := TunnelAddresses(t.Index)
	if err != nil {
		return "", err
	}
	me, peer, addr, allowed := t.Cred.To, t.Cred.From, to, from
	if end == "from" {
		me, peer, addr, allowed = t.Cred.From, t.Cred.To, from, to
	}
	o := t.Cred.Obfuscation
	lines := []string{"[Interface]", "PrivateKey = " + me.PrivateKey, "Address = " + addr + "/30"}
	if end == "to" {
		lines = append(lines, "ListenPort = "+strconv.Itoa(t.Port))
	}
	lines = append(lines, "Table = off")
	for _, kv := range []struct {
		k string
		v int64
	}{{"Jc", o.Jc}, {"Jmin", o.Jmin}, {"Jmax", o.Jmax}, {"S1", o.S1}, {"S2", o.S2}, {"S3", o.S3}, {"S4", o.S4}, {"H1", o.H1}, {"H2", o.H2}, {"H3", o.H3}, {"H4", o.H4}} {
		lines = append(lines, kv.k+" = "+strconv.FormatInt(kv.v, 10))
	}
	lines = append(lines, "", "[Peer]", "PublicKey = "+peer.PublicKey, "AllowedIPs = "+allowed+"/32")
	if end == "from" && peerHost != "" {
		host := peerHost
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		lines = append(lines, "Endpoint = "+host+":"+strconv.Itoa(t.Port), "PersistentKeepalive = 25")
	}
	lines = append(lines, "")
	return strings.Join(lines, "\n"), nil
}
