package render

import (
	"crypto/sha256"
	"encoding/base64"
	"strconv"
	"strings"
	"unicode/utf16"
)

// ShadowsocksOptions contains only the profile fields a SIP002 client uses.
type ShadowsocksOptions struct {
	Method    string `json:"method"`
	ServerPSK string `json:"serverPsk,omitempty"`
}

func (s ShadowsocksOptions) Valid() bool {
	switch s.Method {
	case "2022-blake3-aes-128-gcm", "2022-blake3-aes-256-gcm", "2022-blake3-chacha20-poly1305":
		// The profile schema limits the client key to 128 UTF-16 code units.
		// Binding overrides may predate that limit.
		units := 0
		for _, r := range s.ServerPSK {
			units += utf16.RuneLen(r)
			if units > 128 {
				return false
			}
		}
		return true
	case "aes-128-gcm", "aes-256-gcm", "chacha20-ietf-poly1305":
		return s.ServerPSK == ""
	default:
		return false
	}
}

func (s ShadowsocksOptions) ClientPassword(uuid string) string {
	// Same per-user key as apps/node/internal/core.DeriveSsPassword.
	digest := sha256.Sum256([]byte(uuid + ":ss"))
	key := digest[:]
	if s.Method == "2022-blake3-aes-128-gcm" {
		key = key[:16]
	}
	password := base64.StdEncoding.EncodeToString(key)
	if s.ServerPSK != "" && strings.HasPrefix(s.Method, "2022-") {
		password = s.ServerPSK + ":" + password
	}
	return password
}

func (s ShadowsocksOptions) URI(uuid, host string, port int, name string) string {
	userinfo := base64.RawURLEncoding.EncodeToString([]byte(s.Method + ":" + s.ClientPassword(uuid)))
	return "ss://" + userinfo + "@" + host + ":" + strconv.Itoa(port) + "#" + EncodeURIComponent(name)
}
