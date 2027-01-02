package mirror

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

// Keys are endpoint DTO constants. Write in Fastify object-insertion order. An
// optional RawMessage is missing only when nil: JSON null is still a property.
type publicObject struct {
	bytes.Buffer
	err error
}

func (o *publicObject) field(key string, value any) {
	if o.err != nil {
		return
	}
	data, err := httpjson.Marshal(value)
	if err != nil {
		o.err = ErrConfigUnavailable
		return
	}
	if o.Len() == 0 {
		o.WriteByte('{')
	} else {
		o.WriteByte(',')
	}
	o.WriteByte('"')
	o.WriteString(key)
	o.WriteString(`":`)
	o.Write(data)
}
func (o *publicObject) optional(key string, raw json.RawMessage) {
	if raw == nil {
		return
	}
	// NDJSON encoders may escape <, &, and separators. Decode once so the public
	// answer follows JSON.stringify regardless of the snapshot writer's escaping.
	var value any
	if json.Unmarshal(raw, &value) != nil {
		o.err = ErrConfigUnavailable
		return
	}
	o.field(key, value)
}
func isoExpiry(t time.Time) string {
	t = t.UTC()
	year := t.Year()
	if year >= 0 && year <= 9999 {
		return t.Format("2006-01-02T15:04:05.000Z")
	}
	return fmt.Sprintf("%+07d", year) + t.Format("-01-02T15:04:05.000Z")
}

func (s Subscriber) jsonBody(rows []subscriptionLine, describe bool) (string, error) {
	if s.settings == nil || s.settings.Full == nil || !s.settings.Full.JSONCatalog || s.User.TrafficUsedBytes == nil {
		return "", ErrConfigUnavailable
	}
	var user publicObject
	u := s.User
	user.field("id", u.ID)
	user.field("shortId", u.ShortID)
	user.field("username", u.Username)
	user.field("status", u.Status)
	var expiry *string
	if u.ExpireAt != nil {
		v := isoExpiry(*u.ExpireAt)
		expiry = &v
	}
	user.field("expireAt", expiry)
	var limit *float64
	if u.TrafficLimitBytes != nil {
		v := float64(*u.TrafficLimitBytes)
		limit = &v
	}
	user.field("trafficLimitBytes", limit)
	user.field("trafficUsedBytes", float64(*u.TrafficUsedBytes))
	if user.err != nil {
		return "", user.err
	}
	var out strings.Builder
	out.WriteString(`{"user":`)
	out.Write(user.Bytes())
	out.WriteString(`},"endpoints":[`)
	const maxBody = 32 << 20
	for i, row := range rows {
		endpoint, err := s.publicEndpoint(row, describe)
		if err != nil {
			return "", err
		}
		if out.Len()+len(endpoint)+3 > maxBody {
			return "", ErrConfigUnavailable
		}
		if i != 0 {
			out.WriteByte(',')
		}
		out.Write(endpoint)
	}
	out.WriteString("]}")
	return render.PublicJSONText(out.String()), nil
}

func (s Subscriber) publicEndpoint(row subscriptionLine, describe bool) ([]byte, error) {
	h := row.host
	if h == nil || h.Full == nil || h.Hidden || h.ID == "" || h.NodeID == "" {
		return nil, ErrConfigUnavailable
	}
	meta := h.publicJSON
	if meta == nil || (describe && h.Full.DescriptionUnavailable) {
		return nil, ErrConfigUnavailable
	}
	kind := h.endpointKind()
	protocol := protocolOf(kind)
	// Refuse a document that would need a shared core credential. A URI may
	// itself carry that credential, so decide before calling any link builder.
	if h.Hysteria != nil && (string(meta["obfsState"]) == `"unavailable"` || h.Hysteria.ObfsPassword != "") {
		return nil, ErrConfigUnavailable
	}
	if h.Shadowsocks != nil && h.Shadowsocks.ServerPSK != "" {
		return nil, ErrConfigUnavailable
	}
	if kind == "shadowtls" && (h.Full.ShadowTLS == nil || h.Full.ShadowTLS.Password != "") {
		return nil, ErrConfigUnavailable
	}
	var o publicObject
	o.field("protocol", protocol)
	if kind == "socks" || kind == "http" {
		o.field("subprotocol", kind)
	}
	o.field("nodeName", row.name)
	o.field("host", h.Link.Host)
	o.field("port", h.Link.Port)
	key := h.ID
	if row.route != nil {
		key += "|route-" + strconv.Itoa(row.route.tag)
	}
	o.field("nodeId", h.NodeID)
	o.field("hostId", h.ID)
	o.field("key", key)
	if row.multiHost {
		o.field("hostRemark", h.Remark)
	}
	for _, k := range []string{"alpn", "allowInsecure", "securityLayer", "disableForFormats"} {
		o.optional(k, meta[k])
	}
	if describe && h.Full.ServerDescription != "" {
		o.field("serverDescription", h.Full.ServerDescription)
	}
	o.optional("engine", meta["engine"])
	uri := h.uri(s.User, row.name)
	uuid := s.User.Credentials.XrayUUID
	if row.route != nil {
		uri = taggedLink(uri, uuid, row.name, row.route.tag)
		uuid = taggedUUID(uuid, row.route.tag)
	}
	switch kind {
	case "vless", "vmess", "trojan":
		o.field("uuid", uuid)
		for _, k := range []string{"publicKey", "shortId", "sni", "flow", "fingerprint"} {
			if v := meta[k]; v == nil || string(v) == "null" {
				o.field(k, "")
			} else {
				o.optional(k, v)
			}
		}
		o.field("network", h.Link.NetworkName())
		for _, k := range []string{"path", "hostHeader", "serviceName"} {
			o.optional(k, meta[k])
		}
		if v := meta["xhttpMode"]; h.Link.NetworkName() == "xhttp" && v != nil && string(v) != "null" && string(v) != `""` && string(v) != "0" && string(v) != "false" {
			o.optional("xhttpMode", v)
		}
		o.field("subprotocol", kind)
		o.field("uri", uri)
		if len(row.exits) > 0 {
			type exit struct {
				Label     string `json:"label"`
				Tag       int    `json:"tag"`
				CascadeID string `json:"cascadeId"`
			}
			exits := make([]exit, 0, len(row.exits))
			for _, v := range row.exits {
				exits = append(exits, exit{v.label, v.tag, h.CascadeID})
			}
			o.field("cascadeExits", exits)
		}
		if row.route != nil {
			o.field("routeLabel", row.name)
		}
	case "http", "socks":
		o.field("username", s.User.Username)
		o.field("password", uuid)
		o.field("uri", uri)
		if kind == "socks" {
			o.field("tgUri", render.TelegramSocksURI(h.Link.Host, h.Link.Port, s.User.Username, uuid))
		}
	case "hysteria":
		o.field("password", s.User.Credentials.HysteriaPassword)
		switch string(meta["obfsState"]) {
		case `"null"`:
			o.field("obfsPassword", nil)
		case `"empty"`:
			o.field("obfsPassword", "")
		}
		o.optional("upMbps", h.Full.HysteriaUpMbps)
		o.optional("downMbps", h.Full.HysteriaDownMbps)
		o.optional("portHoppingStart", meta["portHoppingStart"])
		o.optional("portHoppingEnd", meta["portHoppingEnd"])
		if h.Hysteria.PinSHA256 != "" {
			if h.Full.HysteriaCertPEM == "" || h.Full.HysteriaTLSName == "" {
				return nil, ErrConfigUnavailable
			}
			o.field("tlsPin", struct {
				Digest string `json:"certSha256"`
				Cert   string `json:"certPem"`
				Name   string `json:"serverName"`
			}{h.Hysteria.PinSHA256, h.Full.HysteriaCertPEM, h.Full.HysteriaTLSName})
		}
		o.field("uri", uri)
	case "amneziawg":
		data, err := s.awgJSONFields(row)
		if err != nil {
			return nil, err
		}
		for _, k := range []string{"privateKey", "allowedIp", "serverPublicKey", "jc", "jmin", "jmax", "s1", "s2", "s3", "s4", "h1", "h2", "h3", "h4", "i1", "i2", "i3", "i4", "i5", "geometry3"} {
			if v, ok := data[k]; ok {
				o.field(k, v)
			}
		}
		o.field("uri", "")
	case "mtproto":
		secret := render.MTProtoSecret(h.BindingID, h.Extra.Domain)
		o.field("secret", secret)
		o.field("domain", h.Extra.Domain)
		o.field("uri", uri)
		canonical := render.MTProtoURI(h.Link.Host, h.Link.Port, secret)
		o.field("tmeUri", "https://t.me/proxy?"+strings.TrimPrefix(canonical, "tg://proxy?"))
	case "mieru", "naive":
		password := uuid
		if kind == "naive" {
			password = s.User.Credentials.NaivePassword
		}
		o.field("username", s.User.Username)
		o.field("password", password)
		if kind == "mieru" {
			o.optional("mtu", meta["mtu"])
		}
		o.field("uri", uri)
	case "shadowsocks":
		o.field("method", h.Shadowsocks.Method)
		o.field("password", h.Shadowsocks.ClientPassword(uuid))
		o.field("uri", uri)
	case "tuic", "anytls":
		if kind == "tuic" {
			o.field("uuid", uuid)
		}
		o.field("password", render.DerivedPassword(uuid, kind))
		o.field("serverName", h.Extra.ServerName)
		if kind == "tuic" {
			o.field("congestionControl", h.Extra.CongestionControl)
		}
		o.field("uri", uri)
	case "shadowtls":
		o.field("shadowtlsPassword", render.DerivedPassword(uuid, kind))
		o.field("handshake", h.Full.ShadowTLS.Handshake)
		o.field("ssMethod", h.Full.ShadowTLS.Method)
		o.field("ssPassword", "")
		o.field("uri", "")
	default:
		return nil, ErrConfigUnavailable
	}
	if o.err != nil {
		return nil, o.err
	}
	o.WriteByte('}')
	return o.Bytes(), nil
}
