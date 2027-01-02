package render

import (
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

// AWGProfile is the client-facing projection. Geometry is kept in JSONB key
// order for the structured subscription; peer and subscriber material is joined
// separately after authorization.
type AWGProfile struct {
	ServerPublicKey  string          `json:"serverPublicKey"`
	Obfuscation      json.RawMessage `json:"obfuscation"`
	Geometry3        json.RawMessage `json:"geometry3,omitempty"`
	GeometryHasExtra bool            `json:"geometryHasExtra,omitempty"`
}

func (p *AWGProfile) Clone() *AWGProfile {
	if p == nil {
		return nil
	}
	clone := *p
	clone.Obfuscation = slices.Clone(p.Obfuscation)
	clone.Geometry3 = slices.Clone(p.Geometry3)
	return &clone
}

var errAWGMaterial = errors.New("client tunnel properties unavailable")

func awgBase() []string {
	return []string{"jc", "jmin", "jmax", "s1", "s2", "s3", "s4", "h1", "h2", "h3", "h4"}
}
func awgDecoys() []string { return []string{"i1", "i2", "i3", "i4", "i5"} }
func awgTimers() []string {
	return []string{"contentPaddingAddition", "rekeyAfterTime", "rekeyTimeout", "rejectAfterTime", "keepaliveTimeout", "maxHandshakeAttempts"}
}

func singleLine(s string, limit int) bool {
	return len(s) <= limit && !strings.ContainsAny(s, "\x00\r\n")
}

func awgObject(raw json.RawMessage, geometry bool) (map[string]any, error) {
	var m map[string]any
	if len(raw) > 32<<10 || json.Unmarshal(raw, &m) != nil || m == nil {
		return nil, errAWGMaterial
	}
	for k, v := range m {
		switch {
		case geometry && (k == "headerProtectionKey" || slices.Contains(awgTimers(), k) || slices.Contains(awgBase()[7:], k)), slices.Contains(awgDecoys(), k):
			if v == nil && slices.Contains(awgDecoys(), k) {
				continue
			}
			s, ok := v.(string)
			if !ok || !singleLine(s, 512) {
				return nil, errAWGMaterial
			}
		case !geometry && v == nil && (k == "s3" || k == "s4"):
			// Older profiles can store an explicit null. JSON retains it while
			// legacy wg-quick and the AmneziaVPN container omit the directive.
			continue
		case slices.Contains(awgBase(), k), geometry && k == "mtu":
			n, ok := v.(float64)
			if !ok || n < 0 || n > math.MaxUint32 || math.Trunc(n) != n {
				return nil, errAWGMaterial
			}
		case geometry && k == "randomTrailers":
			if v != true {
				return nil, errAWGMaterial
			}
		default:
			return nil, errAWGMaterial
		}
	}
	return m, nil
}

// ParseAWGProfile validates the bounded SQL projection before it can enter a snapshot.
func ParseAWGProfile(raw []byte, generation3 bool) *AWGProfile {
	var p AWGProfile
	if len(raw) == 0 || len(raw) > 48<<10 || json.Unmarshal(raw, &p) != nil || !singleLine(p.ServerPublicKey, 512) {
		return nil
	}
	if _, err := awgObject(p.Obfuscation, false); err != nil {
		return nil
	}
	if generation3 {
		g, err := awgObject(p.Geometry3, true)
		if err != nil {
			return nil
		}
		key, _ := g["headerProtectionKey"].(string)
		decoded, err := base64.StdEncoding.DecodeString(key)
		if err != nil || len(decoded) != 32 {
			return nil
		}
	} else {
		p.Geometry3 = nil
	}
	return &p
}

type AWGClient struct {
	Profile                    *AWGProfile
	Generation3                bool
	Host, Name, PrivateKey, IP string
	PSKSHA256                  string
	PresharedKey               string `json:"-"`
	Port                       int
}

func (c AWGClient) presharedKey() ([]byte, bool, error) {
	if c.PSKSHA256 == "" && c.PresharedKey == "" {
		return nil, false, nil
	}
	if c.PSKSHA256 == "" || c.PresharedKey == "" || len(c.PSKSHA256) != sha256.Size*2 {
		return nil, false, errAWGMaterial
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(c.PresharedKey)
	if err != nil || len(raw) != 32 || bytes.Equal(raw, make([]byte, len(raw))) || base64.StdEncoding.EncodeToString(raw) != c.PresharedKey {
		return nil, false, errAWGMaterial
	}
	digest := sha256.Sum256(raw)
	if fmt.Sprintf("%x", digest) != c.PSKSHA256 {
		return nil, false, errAWGMaterial
	}
	private, err := canonicalAWGPrivateKey(c.PrivateKey)
	if err != nil {
		return nil, false, errAWGMaterial
	}
	server, err := canonicalAWGPublicKey(c.Profile.ServerPublicKey)
	if err != nil || bytes.Equal(raw, private.Bytes()) || bytes.Equal(raw, private.PublicKey().Bytes()) || bytes.Equal(private.PublicKey().Bytes(), server) || bytes.Equal(raw, server) {
		return nil, false, errAWGMaterial
	}
	return raw, true, nil
}

func (c AWGClient) material() (map[string]any, map[string]any, error) {
	p := c.Profile
	ip, err := netip.ParseAddr(c.IP)
	if p == nil || err != nil || !ip.Is4() || c.PrivateKey == "" || !singleLine(c.PrivateKey, 512) || !singleLine(p.ServerPublicKey, 512) ||
		c.Host == "" || !singleLine(c.Host, 1024) || c.Port <= 0 || c.Port > 65535 {
		return nil, nil, errAWGMaterial
	}
	if _, _, err := c.presharedKey(); err != nil {
		return nil, nil, err
	}
	obf, err := awgObject(p.Obfuscation, false)
	if err != nil {
		return nil, nil, err
	}
	if c.Generation3 {
		geo, err := awgObject(p.Geometry3, true)
		if err != nil {
			return nil, nil, err
		}
		return obf, geo, nil
	}
	if len(p.Geometry3) > 0 && !bytes.Equal(p.Geometry3, []byte("null")) {
		return nil, nil, errAWGMaterial
	}
	return obf, nil, nil
}

func (c AWGClient) JSONFields() (map[string]any, error) {
	_, enabled, err := c.presharedKey()
	if err != nil {
		return nil, err
	}
	if enabled {
		return nil, errAWGMaterial
	}
	obf, geo, err := c.material()
	if err != nil {
		return nil, err
	}
	for _, k := range awgDecoys() {
		if obf[k] == nil {
			obf[k] = ""
		}
	}
	obf["privateKey"] = c.PrivateKey
	obf["allowedIp"] = c.IP + "/32"
	obf["serverPublicKey"] = c.Profile.ServerPublicKey
	if geo != nil {
		// The old structured format includes all original geometry properties.
		// Never pass through an unrecognized property in order to imitate it.
		if c.Profile.GeometryHasExtra {
			return nil, errAWGMaterial
		}
		obf["geometry3"] = slices.Clone(c.Profile.Geometry3)
	}
	return obf, nil
}

type awgField struct{ name, value string }

func awgValue(v any) (string, bool) {
	switch v := v.(type) {
	case string:
		return v, true
	case float64:
		return strconv.FormatUint(uint64(v), 10), true
	}
	return "", false
}

func (c AWGClient) lines() ([]awgField, string, error) {
	o, geo, err := c.material()
	if err != nil {
		return nil, "", err
	}
	mtu := ""
	if c.Generation3 {
		o = geo
		var ok bool
		if mtu, ok = awgValue(o["mtu"]); !ok {
			return nil, "", errAWGMaterial
		}
	}
	var fields []awgField
	for _, key := range awgBase() {
		v, ok := awgValue(o[key])
		if !c.Generation3 && (key == "s3" || key == "s4") && (!ok || v == "0") {
			continue
		}
		if !ok {
			return nil, "", errAWGMaterial
		}
		fields = append(fields, awgField{strings.ToUpper(key[:1]) + key[1:], v})
	}
	for _, key := range awgDecoys() {
		if s, _ := o[key].(string); s != "" {
			fields = append(fields, awgField{strings.ToUpper(key), s})
		}
	}
	if c.Generation3 {
		for _, key := range append([]string{"headerProtectionKey"}, awgTimers()...) {
			s, ok := o[key].(string)
			if !ok || s == "" {
				return nil, "", errAWGMaterial
			}
			fields = append(fields, awgField{strings.ToUpper(key[:1]) + key[1:], s})
		}
		fields = append(fields, awgField{"RandomTrailers", "on"})
	}
	return fields, mtu, nil
}

func (c AWGClient) WGConf() (string, error) {
	lines, mtu, err := c.lines()
	if err != nil {
		return "", err
	}
	psk, enabled, err := c.presharedKey()
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("[Interface]\nPrivateKey = " + c.PrivateKey + "\nAddress = " + c.IP + "/32\n")
	if mtu != "" {
		b.WriteString("MTU = " + mtu + "\n")
	}
	for _, f := range lines {
		b.WriteString(f.name + " = " + f.value + "\n")
	}
	b.WriteString("\n[Peer]\nPublicKey = " + c.Profile.ServerPublicKey + "\n")
	if enabled {
		b.WriteString("PresharedKey = " + base64.StdEncoding.EncodeToString(psk) + "\n")
	}
	b.WriteString("AllowedIPs = 0.0.0.0/0, ::/0\nEndpoint = " + c.Host + ":" + strconv.Itoa(c.Port) + "\nPersistentKeepalive = 25\n")
	return b.String(), nil
}

func (c AWGClient) VPNLink() (string, error) {
	lines, _, err := c.lines()
	if err != nil {
		return "", err
	}
	_, enabled, err := c.presharedKey()
	if err != nil {
		return "", err
	}
	if enabled {
		return "", errAWGMaterial
	}
	cfg, err := c.vpnLastConfig(lines)
	if err != nil {
		return "", err
	}
	name := "amnezia-awg"
	awg := map[string]any{"last_config": string(cfg), "port": strconv.Itoa(c.Port), "transport_proto": "udp"}
	if c.Generation3 {
		name = "amnezia-awg2"
		awg["protocol_version"] = "3.1"
	} else {
		awg["isThirdPartyConfig"] = true
	}
	doc := map[string]any{"containers": []any{map[string]any{"awg": awg, "container": name}}, "defaultContainer": name, "description": "AmneziaWG " + c.Name, "hostName": c.Host}
	data, err := awgVPNJSON(doc)
	if err != nil {
		return "", err
	}
	// Qt qCompress prefixes a zlib stream with its uncompressed size.
	var b bytes.Buffer
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(data)))
	b.Write(header[:])
	w, err := zlib.NewWriterLevel(&b, 8)
	if err != nil {
		return "", fmt.Errorf("initialize AWG compressor: %w", err)
	}
	if _, err = w.Write(data); err != nil {
		return "", fmt.Errorf("compress AWG configuration: %w", err)
	}
	if err = w.Close(); err != nil {
		return "", fmt.Errorf("finish AWG compression: %w", err)
	}
	return "vpn://" + base64.RawURLEncoding.EncodeToString(b.Bytes()), nil
}

// The app reads last_config as a JSON string. Keep the insertion order of
// Fastify's two object builders inside that string.
func (c AWGClient) vpnLastConfig(lines []awgField) ([]byte, error) {
	if !c.Generation3 {
		var padding []awgField
		ordered := make([]awgField, 0, len(lines))
		for _, f := range lines {
			if f.name == "S3" || f.name == "S4" {
				padding = append(padding, f)
				continue
			}
			ordered = append(ordered, f)
			if f.name == "H4" {
				ordered = append(ordered, padding...)
			}
		}
		lines = ordered
	}
	connection := struct {
		AllowedIPs []string `json:"allowed_ips"`
		IP         string   `json:"client_ip"`
		PrivateKey string   `json:"client_priv_key"`
		Host       string   `json:"hostName"`
		Keepalive  string   `json:"persistent_keep_alive"`
		Port       int      `json:"port"`
		ServerKey  string   `json:"server_pub_key"`
	}{[]string{"0.0.0.0/0", "::/0"}, c.IP + "/32", c.PrivateKey, c.Host, "25", c.Port, c.Profile.ServerPublicKey}
	tail, err := awgVPNJSON(connection)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	b.WriteByte('{')
	for _, f := range lines {
		// Field names come from the fixed AWG directive lists.
		b.WriteString(`"` + f.name + `":`)
		value, err := awgVPNJSON(f.value)
		if err != nil {
			return nil, err
		}
		b.Write(value)
		b.WriteByte(',')
	}
	b.Write(tail[1:])
	return b.Bytes(), nil
}

func awgVPNJSON(value any) ([]byte, error) {
	data, err := httpjson.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode AWG configuration: %w", err)
	}
	if !bytes.Contains(data, []byte(`\u202`)) {
		return data, nil
	}
	// JSON.stringify emits line and paragraph separators literally. Skip
	// escaped backslashes so a literal "\u2028" in a setting stays literal.
	var out bytes.Buffer
	for i := 0; i < len(data); {
		if data[i] != '\\' || i+1 == len(data) {
			out.WriteByte(data[i])
			i++
			continue
		}
		if i+5 < len(data) && string(data[i+1:i+5]) == "u202" && (data[i+5] == '8' || data[i+5] == '9') {
			out.WriteRune('\u2028' + rune(data[i+5]-'8'))
			i += 6
			continue
		}
		out.Write(data[i : i+2])
		i += 2
	}
	return out.Bytes(), nil
}
