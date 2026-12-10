package nodematerial

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"math/big"
	"time"
)

type identity struct {
	cert        *x509.Certificate
	key         *rsa.PrivateKey
	pem, keyPEM string
}

func loadIdentity(certPEM, keyPEM string) (identity, error) {
	pair, err := tls.X509KeyPair([]byte(certPEM), []byte(keyPEM))
	if err != nil || len(pair.Certificate) != 1 {
		return identity{}, errors.New("invalid stored issuance identity")
	}
	cert, err := x509.ParseCertificate(pair.Certificate[0])
	key, ok := pair.PrivateKey.(*rsa.PrivateKey)
	if err != nil || !ok {
		return identity{}, errors.New("invalid stored issuance identity")
	}
	return identity{cert: cert, key: key, pem: certPEM, keyPEM: keyPEM}, nil
}

func templateFor(name string, now time.Time, lifetime time.Duration) (*x509.Certificate, error) {
	maxSerial := new(big.Int).Lsh(big.NewInt(1), 127)
	serial, err := rand.Int(rand.Reader, maxSerial)
	if err != nil {
		return nil, errors.New("generate certificate serial")
	}
	if serial.Sign() == 0 {
		serial.SetInt64(1)
	}
	return &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: name}, NotBefore: now, NotAfter: now.Add(lifetime),
		SignatureAlgorithm: x509.SHA256WithRSA, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment}, nil
}

func mint(t *x509.Certificate, signer identity) (identity, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return identity{}, errors.New("generate certificate key")
	}
	parent := signer.cert
	priv := signer.key
	if parent == nil {
		parent = t
		priv = key
	}
	// Fastify marks extended key usage critical on both kinds of leaf. Go's
	// x509 builder makes it non-critical unless the extension is supplied.
	if len(t.ExtKeyUsage) > 0 {
		usages := make([]asn1.ObjectIdentifier, 0, len(t.ExtKeyUsage))
		oidByUsage := map[x509.ExtKeyUsage]asn1.ObjectIdentifier{
			x509.ExtKeyUsageServerAuth: {1, 3, 6, 1, 5, 5, 7, 3, 1},
			x509.ExtKeyUsageClientAuth: {1, 3, 6, 1, 5, 5, 7, 3, 2},
		}
		for _, eku := range t.ExtKeyUsage {
			oid, ok := oidByUsage[eku]
			if !ok {
				return identity{}, errors.New("unsupported certificate purpose")
			}
			usages = append(usages, oid)
		}
		value, e := asn1.Marshal(usages)
		if e != nil {
			return identity{}, errors.New("encode certificate purpose")
		}
		t.ExtraExtensions = append(t.ExtraExtensions, pkix.Extension{Id: asn1.ObjectIdentifier{2, 5, 29, 37}, Critical: true, Value: value})
	}
	der, err := x509.CreateCertificate(rand.Reader, t, parent, &key.PublicKey, priv)
	if err != nil {
		return identity{}, errors.New("issue certificate")
	}
	pk, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return identity{}, errors.New("encode certificate key")
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return identity{}, errors.New("read issued certificate")
	}
	return identity{cert: cert, key: key, pem: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		keyPEM: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pk}))}, nil
}

func generateAuthority(now time.Time) (identity, error) {
	t, err := templateFor("Iceslab CA", now, 3650*24*time.Hour)
	if err != nil {
		return identity{}, err
	}
	t.IsCA = true
	t.MaxPathLenZero = true
	t.KeyUsage = x509.KeyUsageCertSign | x509.KeyUsageCRLSign
	return mint(t, identity{})
}

func generateClient(root identity, now time.Time) (identity, error) {
	t, err := templateFor("Iceslab-Client", now, 3650*24*time.Hour)
	if err != nil {
		return identity{}, err
	}
	t.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	return mint(t, root)
}

func nodeUsages() []x509.ExtKeyUsage {
	return []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}
}

func caUsable(root identity, now time.Time) bool {
	c := root.cert
	// CheckSignatureFrom enforces keyCertSign on a nonzero KeyUsage. An
	// explicitly empty extension is invalid; the same parsed zero is also
	// used for legacy trust anchors without the optional extension.
	if c.KeyUsage == 0 {
		for _, ext := range c.Extensions {
			if ext.Id.Equal(asn1.ObjectIdentifier{2, 5, 29, 15}) {
				return false
			}
		}
	}
	return c.IsCA && len(c.UnhandledCriticalExtensions) == 0 && c.CheckSignatureFrom(c) == nil && !now.Before(c.NotBefore) && now.Before(c.NotAfter)
}

func clientUsable(root, client identity, now time.Time) bool {
	c := client.cert
	return !c.IsCA && len(c.ExtKeyUsage) == 1 && c.ExtKeyUsage[0] == x509.ExtKeyUsageClientAuth && c.CheckSignatureFrom(root.cert) == nil &&
		!now.Before(c.NotBefore) && now.Before(c.NotAfter) && c.KeyUsage&x509.KeyUsageDigitalSignature != 0
}
