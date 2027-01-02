package amneziawg

import (
	"bytes"
	"crypto/ecdh"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
)

// ErrDevicePSK reports a local lookup or fingerprint failure without exposing key material.
var ErrDevicePSK = errors.New("amneziawg device PSK is unavailable or does not match")

// devicePSKFingerprint accepts only the WireGuard representation of a
// nonzero key. Neither malformed material nor lookup errors are exposed.
func devicePSKFingerprint(key string) (string, error) {
	const keyBytes = 32
	if len(key) != base64.StdEncoding.EncodedLen(keyBytes) {
		return "", ErrDevicePSK
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(key)
	defer clear(raw)
	if err != nil || len(raw) != keyBytes || [keyBytes]byte(raw) == ([keyBytes]byte{}) || base64.StdEncoding.EncodeToString(raw) != key {
		return "", ErrDevicePSK
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func (a *Adapter) resolveDevicePSK(peer Peer) (string, error) {
	return a.resolveDevicePSKForInbound(a.cfg.Inbound, peer)
}

func (a *Adapter) resolveDevicePSKForInbound(inbound InboundConfig, peer Peer) (string, error) {
	var key string
	if a.cfg.DevicePSK != nil {
		var err error
		key, err = a.cfg.DevicePSK(peer.PublicKey)
		if err != nil {
			return "", ErrDevicePSK
		}
	}
	if key == "" && peer.PSKSHA256 == "" {
		return "", nil
	}
	digest, err := devicePSKFingerprint(key)
	if err != nil || digest != peer.PSKSHA256 || !devicePSKIndependent(digest, inbound.PrivateKey, peer.PublicKey) {
		return "", ErrDevicePSK
	}
	return key, nil
}

func (a *Adapter) renderConfig(inbound InboundConfig, peers []Peer) (string, error) {
	return renderConfigWithPSK(inbound, peers, func(peer Peer) (string, error) {
		return a.resolveDevicePSKForInbound(inbound, peer)
	})
}

// A PSK must be independent of the interface and device keys. Compare the
// fingerprints of the decoded keys so alternate base64 spellings cannot bypass
// the check and comparisons with the private key do not depend on its prefix.
func devicePSKIndependent(digest, serverPrivate, clientPublic string) bool {
	privateRaw, err := base64.StdEncoding.DecodeString(serverPrivate)
	defer clear(privateRaw)
	if err != nil {
		return false
	}
	private, err := ecdh.X25519().NewPrivateKey(privateRaw)
	if err != nil {
		return false
	}
	clientRaw, err := base64.StdEncoding.DecodeString(clientPublic)
	if err != nil || len(clientRaw) != 32 {
		return false
	}
	match := 0
	for _, raw := range [][]byte{privateRaw, private.PublicKey().Bytes(), clientRaw} {
		sum := sha256.Sum256(raw)
		var encoded [sha256.Size * 2]byte
		hex.Encode(encoded[:], sum[:])
		match |= subtle.ConstantTimeCompare([]byte(digest), encoded[:])
	}
	return match == 0
}

// During retirement the provider may already have removed the keys. Compare
// the file with the saved roster by substituting PSK fingerprints on both sides.
func fingerprintPSKConfig(config []byte) ([]byte, error) {
	prefix := []byte("PresharedKey = ")
	lines := bytes.Split(config, []byte("\n"))
	for i, line := range lines {
		if key, ok := bytes.CutPrefix(line, prefix); ok {
			digest, err := devicePSKFingerprint(string(key))
			if err != nil {
				return nil, err
			}
			lines[i] = append(bytes.Clone(prefix), digest...)
		}
	}
	return bytes.Join(lines, []byte("\n")), nil
}
