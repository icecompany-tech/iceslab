package kernel

import (
	"crypto/sha256"
	"encoding/base64"
)

// DerivedProtocolPassword is the stable subscription and node credential for
// TUIC, AnyTLS or ShadowTLS, as in the Fastify credential derivation.
func DerivedProtocolPassword(id, protocol string) string {
	sum := sha256.Sum256([]byte(id + ":" + protocol))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
