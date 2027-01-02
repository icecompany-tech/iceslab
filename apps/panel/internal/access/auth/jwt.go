package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"
)

// claims are the parts of a session token the check reads.
type claims struct {
	Sub      string
	JTI      string
	Iat      float64
	IatMs    float64
	HasIatMs bool
	Exp      float64
	HasExp   bool
}

// verifyHS256 checks a token the way the old backend's verifier does (fast-jwt
// under @fastify/jwt): the signature, then exp and nbf if they are numbers. Only
// HS256 is taken: it is the only thing the old backend signs with (app.ts:291),
// where its verifier would also take HS384 and HS512 made with the same secret.
func verifyHS256(token string, secret []byte, now time.Time) (claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return claims{}, errBadToken
	}
	rawHeader, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return claims{}, errBadToken
	}
	var header struct {
		Alg  string   `json:"alg"`
		Crit []string `json:"crit"`
	}
	if err := json.Unmarshal(rawHeader, &header); err != nil || header.Alg != "HS256" || len(header.Crit) > 0 {
		return claims{}, errBadToken
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return claims{}, errBadToken
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if !hmac.Equal(mac.Sum(nil), signature) {
		return claims{}, errBadToken
	}
	rawPayload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return claims{}, errBadToken
	}
	var payload map[string]any
	if err := json.Unmarshal(rawPayload, &payload); err != nil {
		return claims{}, errBadToken
	}
	nowMs := float64(now.UnixMilli())
	if exp, ok := payload["exp"].(float64); ok && nowMs > exp*1000 {
		return claims{}, errBadToken
	}
	if nbf, ok := payload["nbf"].(float64); ok && nowMs < nbf*1000 {
		return claims{}, errBadToken
	}
	c := claims{}
	c.Sub, _ = payload["sub"].(string)
	c.JTI, _ = payload["jti"].(string)
	c.Iat, _ = payload["iat"].(float64)
	c.IatMs, c.HasIatMs = payload["iatMs"].(float64)
	c.Exp, c.HasExp = payload["exp"].(float64)
	return c, nil
}
