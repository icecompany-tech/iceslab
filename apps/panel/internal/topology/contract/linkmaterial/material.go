// Package linkmaterial defines the persisted credentials shared by cascade
// writes and node renderers.
package linkmaterial

import "encoding/json"

const defaultCongestion = "bbr"

func validCongestion(s string) bool {
	return s == defaultCongestion || s == "cubic" || s == "new_reno"
}

// Reality is a vless leg's REALITY block: the receiving side holds the private key,
// the dialling side presents the public one.
type Reality struct {
	PrivateKey string `json:"privateKey"`
	PublicKey  string `json:"publicKey"`
	ShortID    string `json:"shortId"`
	ServerName string `json:"serverName"`
	Dest       string `json:"dest"`
}

// LinkTLS is the pair a leg's receiving end presents and its dialling end pins.
type LinkTLS struct {
	CertPem string `json:"certPem"`
	KeyPem  string `json:"keyPem"`
}

// LinkCred is a leg's credential, one of four cells by Protocol: vless, shadowsocks,
// hy2, tuic (cascade.config.ts, LinkCred).
type LinkCred struct {
	Protocol     string   `json:"protocol"`
	Port         int      `json:"port"`
	Underlay     string   `json:"underlay,omitempty"`
	UUID         string   `json:"uuid,omitempty"`
	Reality      *Reality `json:"reality,omitempty"`
	Psk          string   `json:"psk,omitempty"`
	Method       string   `json:"method,omitempty"`
	AuthPassword string   `json:"authPassword,omitempty"`
	ObfsPassword string   `json:"obfsPassword,omitempty"`
	TLS          *LinkTLS `json:"tls,omitempty"`
	Password     string   `json:"password,omitempty"`
	Congestion   string   `json:"congestion,omitempty"`
}

// TunnelEnd is one end's key pair.
type TunnelEnd struct {
	PrivateKey string `json:"privateKey"`
	PublicKey  string `json:"publicKey"`
}

// Obfuscation is a leg tunnel's AmneziaWG 1.x obfuscation, every field set.
type Obfuscation struct {
	Jc   int64 `json:"jc"`
	Jmin int64 `json:"jmin"`
	Jmax int64 `json:"jmax"`
	S1   int64 `json:"s1"`
	S2   int64 `json:"s2"`
	S3   int64 `json:"s3"`
	S4   int64 `json:"s4"`
	H1   int64 `json:"h1"`
	H2   int64 `json:"h2"`
	H3   int64 `json:"h3"`
	H4   int64 `json:"h4"`
}

// TunnelCred is what a cascade tunnel's config holds.
type TunnelCred struct {
	From        TunnelEnd   `json:"from"`
	To          TunnelEnd   `json:"to"`
	Obfuscation Obfuscation `json:"obfuscation"`
}

// ParseLinkCred is parseLinkCred (cascade.config.ts:836-905): a stored leg credential,
// nil when it is not whole.
func ParseLinkCred(raw []byte) *LinkCred {
	var o map[string]any
	if json.Unmarshal(raw, &o) != nil || o == nil {
		return nil
	}
	port, ok := o["port"].(float64)
	if !ok {
		return nil
	}
	str := func(m map[string]any, k string) (string, bool) {
		s, ok := m[k].(string)
		return s, ok
	}
	underlay, _ := str(o, "underlay")
	c := &LinkCred{Port: int(port), Underlay: underlay}
	tlsOf := func() *LinkTLS {
		t, ok := o["tls"].(map[string]any)
		if !ok {
			return nil
		}
		cert, ok1 := str(t, "certPem")
		key, ok2 := str(t, "keyPem")
		if !ok1 || !ok2 || cert == "" || key == "" {
			return nil
		}
		return &LinkTLS{CertPem: cert, KeyPem: key}
	}
	switch o["protocol"] {
	case "shadowsocks":
		psk, ok1 := str(o, "psk")
		method, ok2 := str(o, "method")
		if !ok1 || !ok2 {
			return nil
		}
		c.Protocol, c.Psk, c.Method = "shadowsocks", psk, method
		return c
	case "hy2":
		auth, ok1 := str(o, "authPassword")
		obfs, ok2 := str(o, "obfsPassword")
		t := tlsOf()
		if !ok1 || !ok2 || t == nil {
			return nil
		}
		c.Protocol, c.AuthPassword, c.ObfsPassword, c.TLS = "hy2", auth, obfs, t
		return c
	case "tuic":
		uuid, ok1 := str(o, "uuid")
		password, ok2 := str(o, "password")
		t := tlsOf()
		if !ok1 || !ok2 || t == nil {
			return nil
		}
		congestion, _ := str(o, "congestion")
		if !validCongestion(congestion) {
			congestion = defaultCongestion
		}
		c.Protocol, c.UUID, c.Password, c.Congestion, c.TLS = "tuic", uuid, password, congestion, t
		return c
	}
	uuid, ok := str(o, "uuid")
	if !ok {
		return nil
	}
	c.Protocol, c.UUID = "vless", uuid
	if _, marked := o["underlay"]; marked || o["tls"] != nil {
		if c.Underlay != "gre" || o["protocol"] != "vless" {
			return nil
		}
		if _, present := o["reality"]; present {
			return nil
		}
		c.TLS = tlsOf()
		if c.TLS == nil {
			return nil
		}
		return c
	}
	if r, ok := o["reality"].(map[string]any); ok {
		priv, a := str(r, "privateKey")
		pub, b := str(r, "publicKey")
		short, d := str(r, "shortId")
		name, e := str(r, "serverName")
		dest, f := str(r, "dest")
		if a && b && d && e && f {
			c.Reality = &Reality{PrivateKey: priv, PublicKey: pub, ShortID: short, ServerName: name, Dest: dest}
		}
	}
	return c
}

// ParseTunnelCred is parseTunnelCred (cascade-tunnel.ts:136-152): nil when not whole.
func ParseTunnelCred(raw []byte) *TunnelCred {
	var o map[string]any
	if json.Unmarshal(raw, &o) != nil || o == nil {
		return nil
	}
	end := func(v any) *TunnelEnd {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		priv, a := m["privateKey"].(string)
		pub, b := m["publicKey"].(string)
		if !a || !b {
			return nil
		}
		return &TunnelEnd{PrivateKey: priv, PublicKey: pub}
	}
	from, to := end(o["from"]), end(o["to"])
	ob, ok := o["obfuscation"].(map[string]any)
	if from == nil || to == nil || !ok {
		return nil
	}
	nums := map[string]int64{}
	for _, k := range []string{"jc", "jmin", "jmax", "s1", "s2", "s3", "s4", "h1", "h2", "h3", "h4"} {
		n, ok := ob[k].(float64)
		if !ok {
			return nil
		}
		nums[k] = int64(n)
	}
	return &TunnelCred{From: *from, To: *to, Obfuscation: Obfuscation{
		Jc: nums["jc"], Jmin: nums["jmin"], Jmax: nums["jmax"], S1: nums["s1"], S2: nums["s2"], S3: nums["s3"],
		S4: nums["s4"], H1: nums["h1"], H2: nums["h2"], H3: nums["h3"], H4: nums["h4"],
	}}
}
