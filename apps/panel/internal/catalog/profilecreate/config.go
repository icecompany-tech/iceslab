package profilecreate

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	whatwg "github.com/nlnwa/whatwg-url/url"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

// RangeError is the cross-field Hysteria issue at config.Field.
type RangeError struct{ Field, Message string }

func (e *RangeError) Error() string { return e.Message }

func prepare(protocol string, raw json.RawMessage) (map[string]any, error) {
	var c map[string]any
	if json.Unmarshal(raw, &c) != nil || c == nil {
		return nil, errors.New("invalid profile config")
	}
	switch protocol {
	case "shadowsocks", "shadowtls":
		key, method := "serverPsk", "method"
		if protocol == "shadowtls" {
			key, method = "ssPassword", "ssMethod"
		}
		if c[key] == nil || c[key] == "" {
			size := 32
			if c[method] == "2022-blake3-aes-128-gcm" {
				size = 16
			}
			buf := make([]byte, size)
			if _, err := rand.Read(buf); err != nil {
				return nil, errors.New("profile key generation failed")
			}
			c[key] = base64.StdEncoding.EncodeToString(buf)
		}
	case "xray":
		if err := prepareReality(c); err != nil {
			return nil, err
		}
		for field, networks := range map[string]string{"path": "ws httpupgrade xhttp", "host": "ws httpupgrade xhttp", "xhttpMode": "xhttp", "xhttpPaddingBytes": "xhttp", "serviceName": "grpc", "grpcMultiMode": "grpc"} {
			network, _ := c["network"].(string)
			if !member(networks, network) {
				delete(c, field)
			}
		}
		for _, k := range strings.Fields("tcpUserTimeout tcpKeepAliveIdle tcpKeepAliveInterval") {
			if c[k] == nil {
				delete(c, k)
			}
		}
	case "hysteria":
		a, hasA := c["portHoppingStart"].(float64)
		b, hasB := c["portHoppingEnd"].(float64)
		switch {
		case hasA && !hasB:
			return nil, &RangeError{"portHoppingEnd", "port hopping needs both ends of the range: the end is missing"}
		case hasB && !hasA:
			return nil, &RangeError{"portHoppingStart", "port hopping needs both ends of the range: the start is missing"}
		case hasA && hasB && b <= a:
			return nil, &RangeError{"portHoppingEnd", fmt.Sprintf("the end of the port hopping range (%g) must be above its start (%g)", b, a)}
		}
	}
	return c, nil
}

const generatedRealityShortIDCount = 6

var realityShortID = regexp.MustCompile(`^[0-9a-fA-F]{0,16}$`)

func prepareReality(c map[string]any) error {
	if c["security"] != "reality" {
		return nil
	}
	privateKey, _ := c["realityPrivateKey"].(string)
	publicKey, _ := c["realityPublicKey"].(string)
	privateEmpty := strings.TrimSpace(privateKey) == ""
	publicEmpty := strings.TrimSpace(publicKey) == ""
	switch {
	case privateEmpty && publicEmpty:
		privateKey, publicKey, err := kernel.GenerateX25519KeyPair(base64.RawURLEncoding)
		if err != nil {
			return errors.New("REALITY key generation failed")
		}
		c["realityPrivateKey"], c["realityPublicKey"] = privateKey, publicKey
	case privateEmpty || publicEmpty:
		return &RangeError{
			Field:   "realityPrivateKey",
			Message: "REALITY private and public keys must be provided together",
		}
	}

	ids, ok := c["realityShortIds"].([]any)
	if !ok || len(ids) == 0 {
		ids = make([]any, generatedRealityShortIDCount)
		for i := range ids {
			ids[i] = kernel.NewRealityShortID()
		}
		c["realityShortIds"] = ids
		return nil
	}
	for i, value := range ids {
		s, ok := value.(string)
		if !ok || !realityShortID.MatchString(s) {
			continue
		}
		if s == "" {
			ids[i] = kernel.NewRealityShortID()
		}
	}
	c["realityShortIds"] = ids
	return nil
}

func member(list, key string) bool {
	for _, v := range strings.Fields(list) {
		if v == key {
			return true
		}
	}
	return false
}

func historyFields(protocol string) string {
	return map[string]string{
		"xray":      "security tlsServerName tlsRejectUnknownSni realityDest realityServerNames realityXver realityMaxTimeDiff realityLimitFallbackUploadBytesPerSec realityLimitFallbackDownloadBytesPerSec realityMode realityFallbackUpstream flow fingerprint network path host serviceName xhttpMode xhttpPaddingBytes grpcMultiMode tcpUserTimeout tcpKeepAliveIdle tcpKeepAliveInterval subprotocol",
		"hysteria":  "hostname masqueradeUrl brutalUpMbps brutalDownMbps portHoppingStart portHoppingEnd",
		"amneziawg": "subnet obfuscation", "naive": "hostname tlsEmail masqueradeRoot", "shadowsocks": "method", "mtproto": "", "mieru": "mtu", "tuic": "serverName congestionControl", "anytls": "serverName", "shadowtls": "handshake ssMethod",
	}[protocol]
}

func visible(key string, value any) bool {
	if key == "obfuscation" {
		m, ok := value.(map[string]any)
		if !ok {
			return false
		}
		for k, v := range m {
			if !member("jc jmin jmax s1 s2 s3 s4 h1 h2 h3 h4 i1 i2 i3 i4 i5", k) {
				return false
			}
			switch v.(type) {
			case float64, string:
			default:
				return false
			}
		}
		return true
	}
	switch v := value.(type) {
	case map[string]any:
		return false
	case []any:
		if key != "realityServerNames" {
			return false
		}
		for _, s := range v {
			if _, ok := s.(string); !ok {
				return false
			}
		}
	case string:
		if key == "masqueradeUrl" || key == "realityFallbackUpstream" {
			u, err := whatwg.Parse(v)
			if err != nil {
				return !strings.ContainsAny(v, "@?#")
			}
			return u.Username() == "" && u.Password() == "" && u.Search() == "" && u.Hash() == ""
		}
	}
	return true
}
func operatorConfig(protocol string, c map[string]any) map[string]any {
	m := map[string]any{}
	for _, k := range strings.Fields(historyFields(protocol)) {
		if v, ok := c[k]; ok && visible(k, v) {
			m[k] = v
		}
	}
	return m
}
