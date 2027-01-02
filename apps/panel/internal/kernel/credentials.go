package kernel

import (
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
)

// DerivedProtocolPassword is the stable subscription and node credential for
// TUIC, AnyTLS or ShadowTLS, as in the Fastify credential derivation.
func DerivedProtocolPassword(id, protocol string) string {
	sum := sha256.Sum256([]byte(id + ":" + protocol))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// GenerateX25519KeyPair issues an encoded private key and its public key.
func GenerateX25519KeyPair(encoding *base64.Encoding) (privateKey, publicKey string, err error) {
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return "", "", fmt.Errorf("generate key: %w", err)
	}
	return encoding.EncodeToString(key.Bytes()), encoding.EncodeToString(key.PublicKey().Bytes()), nil
}

// NewRealityShortID issues eight random bytes encoded as a REALITY short ID.
func NewRealityShortID() string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}
