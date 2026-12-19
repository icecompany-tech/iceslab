package nodematerial

import (
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/hex"
	"encoding/pem"
	"testing"
	"time"
)

func TestStoredCAKeyUsage(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name              string
		usage             x509.KeyUsage
		empty, isCA, want bool
	}{
		{"absent on a CA", 0, false, true, true},
		{"signing CA", x509.KeyUsageCertSign, false, true, true},
		{"forbidden on a CA", x509.KeyUsageDigitalSignature, false, true, false},
		{"present but empty", 0, true, true, false},
		{"end entity without usage", 0, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tpl, err := templateFor("test issuer", now, time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			tpl.IsCA = tc.isCA
			tpl.KeyUsage = tc.usage
			if tc.empty {
				tpl.ExtraExtensions = []pkix.Extension{{Id: asn1.ObjectIdentifier{2, 5, 29, 15}, Critical: true, Value: []byte{3, 1, 0}}}
			}
			root, err := mint(tpl, identity{})
			if err != nil {
				t.Fatal(err)
			}
			if got := caUsable(root, now); got != tc.want {
				t.Fatalf("caUsable=%v, want %v", got, tc.want)
			}
			if !tc.want {
				return
			}
			if caUsable(root, root.cert.NotAfter) {
				t.Fatal("expired CA was accepted")
			}
			client, err := generateClient(root, now)
			if err != nil {
				t.Fatal(err)
			}
			if !clientUsable(root, client, now) {
				t.Fatal("pinned client is unusable")
			}
			roots := x509.NewCertPool()
			roots.AddCert(root.cert)
			if _, err := client.cert.Verify(x509.VerifyOptions{CurrentTime: now, Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
				t.Fatal("client chain rejected")
			}
			wantPin := sha256.Sum256(client.cert.Raw)
			in := demoInput()
			for range 2 {
				result, err := build(in, root, client, now)
				if err != nil {
					t.Fatal(err)
				}
				blob := decoded(t, Result{Payload: result})
				der, _ := pem.Decode([]byte(blob.NodeCertPEM))
				if der == nil {
					t.Fatal("no node certificate")
				}
				node, err := x509.ParseCertificate(der.Bytes)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := node.Verify(x509.VerifyOptions{CurrentTime: now, Roots: roots, DNSName: "127.0.0.1", KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
					t.Fatal("node chain rejected")
				}
				if blob.CACertPEM != root.pem || blob.PanelClientFingerprint != hex.EncodeToString(wantPin[:]) {
					t.Fatal("existing CA or pin was changed")
				}
			}
		})
	}
}
