package app

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"net"
	"testing"
)

func TestHysteriaIP(t *testing.T) {
	for address, want := range map[string]string{"127.0.0.1:9443": "127.0.0.1", "[2001:db8::1]:443": "2001:db8::1", "2001:DB8::1": "2001:db8::1", "example.invalid:443": "", "localhost": "", "": ""} {
		if got := hysteriaIP(address); got != want {
			t.Errorf("address %q got %q want %q", address, got, want)
		}
	}
}

func TestMintHysteriaTLSBindsIPAndFingerprint(t *testing.T) {
	certPEM, keyPEM, fingerprint, created, err := mintHysteriaTLS("203.0.113.9")
	if err != nil {
		t.Fatal(err)
	}
	if keyPEM == "" || created.IsZero() || len(fingerprint) != sha256.Size*2 {
		t.Fatalf("invalid material metadata")
	}
	bl, _ := pem.Decode([]byte(certPEM))
	if bl == nil {
		t.Fatal("missing certificate PEM")
	}
	cert, err := x509.ParseCertificate(bl.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if len(cert.IPAddresses) != 1 || !cert.IPAddresses[0].Equal(net.ParseIP("203.0.113.9")) {
		t.Fatalf("certificate SAN = %v", cert.IPAddresses)
	}
	h := sha256.Sum256(bl.Bytes)
	if fingerprint != fmtHex(h[:]) {
		t.Fatalf("fingerprint mismatch")
	}
}

func fmtHex(b []byte) string {
	const hex = "0123456789abcdef"
	out := make([]byte, len(b)*2)
	for i, v := range b {
		out[i*2], out[i*2+1] = hex[v>>4], hex[v&15]
	}
	return string(out)
}
