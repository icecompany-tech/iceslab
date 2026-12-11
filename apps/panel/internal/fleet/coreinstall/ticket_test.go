package coreinstall

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodematerial"
)

func TestSignTicketCoversDecodedTicket(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	identity := nodematerial.PanelClientIdentity{CertPEM: "client-cert", KeyPEM: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))}
	ticket := base64.RawURLEncoding.EncodeToString([]byte(`{"purpose":"iceslab.core-install.v1","id":"job"}`))
	got, err := SignTicket(ticket, identity)
	if err != nil {
		t.Fatal(err)
	}
	if got.Ticket != ticket || got.Certificate != identity.CertPEM || got.Signature == "" {
		t.Fatalf("bad signed ticket: %#v", got)
	}
	if _, err := SignTicket("not-base64", identity); err == nil {
		t.Fatal("invalid ticket accepted")
	}
}
