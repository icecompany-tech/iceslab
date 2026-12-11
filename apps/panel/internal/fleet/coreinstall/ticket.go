package coreinstall

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodematerial"
)

// SignedTicket is the material sent to an agent when dispatching an existing
// core-install operation. The private key never leaves the caller's memory.
type SignedTicket struct {
	Ticket      string
	Certificate string
	Signature   string
}

// SignTicket mirrors the Fastify core-install signature: the RSA-SHA256
// signature covers the decoded base64url ticket bytes, not its textual form.
func SignTicket(ticket string, identity nodematerial.PanelClientIdentity) (SignedTicket, error) {
	if ticket == "" || identity.CertPEM == "" || identity.KeyPEM == "" {
		return SignedTicket{}, errors.New("incomplete core installation signing material")
	}
	payload, err := base64.RawURLEncoding.DecodeString(ticket)
	if err != nil || len(payload) == 0 {
		return SignedTicket{}, errors.New("invalid core installation ticket")
	}
	block, _ := pem.Decode([]byte(identity.KeyPEM))
	if block == nil {
		return SignedTicket{}, errors.New("invalid panel client key")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		if legacy, legacyErr := x509.ParsePKCS1PrivateKey(block.Bytes); legacyErr == nil {
			key = legacy
		} else {
			return SignedTicket{}, errors.New("invalid panel client key")
		}
	}
	rsaKey, ok := key.(*rsa.PrivateKey)
	if !ok {
		return SignedTicket{}, errors.New("panel client key is not RSA")
	}
	digest := sha256.Sum256(payload)
	signature, err := rsa.SignPKCS1v15(rand.Reader, rsaKey, crypto.SHA256, digest[:])
	if err != nil {
		return SignedTicket{}, errors.New("sign core installation ticket")
	}
	return SignedTicket{Ticket: ticket, Certificate: identity.CertPEM, Signature: base64.RawURLEncoding.EncodeToString(signature)}, nil
}
