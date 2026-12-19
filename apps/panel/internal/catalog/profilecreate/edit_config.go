package profilecreate

import (
	"encoding/base64"
	"encoding/json"
	"errors"
)

// OperatorConfig is the allowlisted document projection used by create, edit,
// and restore. Never copy the remainder of config into a revision or HTTP error.
func OperatorConfig(protocol string, c map[string]any) map[string]any {
	return operatorConfig(protocol, c)
}

var ErrProtectedKey = errors.New("profile revision would change protected key material")

func fitsPSK(method, key any) bool {
	s, ok := key.(string)
	if !ok {
		return false
	}
	data, e := base64.RawStdEncoding.DecodeString(trimPadding(s))
	if e != nil {
		return false
	}
	n := 32
	if method == "2022-blake3-aes-128-gcm" {
		n = 16
	}
	return len(data) == n
}
func trimPadding(s string) string {
	for len(s) > 0 && s[len(s)-1] == '=' {
		s = s[:len(s)-1]
	}
	return s
}

// PrepareEditedConfig keeps stored operator-omitted keys and applies the same
// field cleanup, ranges and key material defaults as profile creation.
func PrepareEditedConfig(p string, c, old map[string]any, restoring bool) (map[string]any, error) {
	switch p {
	case "shadowtls", "shadowsocks":
		key, method := "serverPsk", "method"
		if p == "shadowtls" {
			key, method = "ssPassword", "ssMethod"
		}
		if restoring && c[method] != old[method] && c[key] != nil && c[key] != "" && !fitsPSK(c[method], c[key]) {
			return nil, ErrProtectedKey
		}
		if c[key] == nil || c[key] == "" {
			if v := old[key]; v != nil && (p == "shadowtls" || fitsPSK(c[method], v)) {
				c[key] = v
			}
		}
	}
	raw, e := json.Marshal(c)
	if e != nil {
		return nil, errors.New("encode edit config failed")
	}
	return prepare(p, raw)
}
