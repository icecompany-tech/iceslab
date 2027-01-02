package linkmaterial

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

const GRESS2022Method = ssMethod

// NewGRESS2022LinkCred issues a server identity and a distinct user identity
// for the one verified GRE Shadowsocks 2022 profile.
func NewGRESS2022LinkCred(port int) (LinkCred, error) {
	if port < 1 || port > 65535 {
		return LinkCred{}, errors.New("invalid GRE SS2022 leg port")
	}
	var keys [64]byte
	if _, err := rand.Read(keys[:]); err != nil {
		return LinkCred{}, fmt.Errorf("issue GRE SS2022 identities: %w", err)
	}
	return LinkCred{Protocol: "shadowsocks", Port: port, Method: GRESS2022Method,
		Psk: base64.StdEncoding.EncodeToString(keys[:32]) + ":" + base64.StdEncoding.EncodeToString(keys[32:])}, nil
}

// GRESS2022Identities separates the outbound credential for the terminal
// listener. Both elements must be canonical, distinct AES-256 keys.
func GRESS2022Identities(c LinkCred) (server, user string, ok bool) {
	if c.Protocol != "shadowsocks" || c.Method != GRESS2022Method {
		return "", "", false
	}
	server, user, found := strings.Cut(c.Psk, ":")
	if !found || server == user || !validGRESS2022Key(server) || !validGRESS2022Key(user) {
		return "", "", false
	}
	return server, user, true
}

func validGRESS2022Key(encoded string) bool {
	key, err := base64.StdEncoding.DecodeString(encoded)
	return err == nil && len(key) == 32 && base64.StdEncoding.EncodeToString(key) == encoded
}
