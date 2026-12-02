package render

import (
	"encoding/base64"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

func LinkSupportsDescription(uri string) bool {
	if strings.HasPrefix(uri, "vmess://") {
		return true
	}
	scheme, _, ok := strings.Cut(uri, "://")
	if !ok || !strings.Contains(uri, "#") {
		return false
	}
	switch scheme {
	case "vless", "trojan", "ss", "socks", "socks5", "wireguard":
		return true
	}
	return false
}

// LinkWithDescription receives an internally generated link. The VMess JSON
// keeps its existing key order with the description added as the final key.
func LinkWithDescription(uri, description string) string {
	if description == "" || !LinkSupportsDescription(uri) {
		return uri
	}
	payload, vmess := strings.CutPrefix(uri, "vmess://")
	if !vmess {
		return uri + "?serverDescription=" + base64.StdEncoding.EncodeToString([]byte(description))
	}
	body, err := base64.StdEncoding.DecodeString(payload)
	if err != nil || len(body) < 2 || body[len(body)-1] != '}' {
		return uri
	}
	value, err := httpjson.Marshal(description)
	if err != nil {
		return uri
	}
	body = append(body[:len(body)-1], `,"serverDescription":`...)
	body = append(body, value...)
	body = append(body, '}')
	return "vmess://" + base64.StdEncoding.EncodeToString(body)
}
