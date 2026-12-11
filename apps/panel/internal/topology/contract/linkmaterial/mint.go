package linkmaterial

import (
	"crypto/ecdh"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/google/uuid"
)

const (
	TLSName     = "link.iceslab.local"
	RealityName = "www.apple.com"
	ssMethod    = "2022-blake3-aes-256-gcm"
)

// NewLinkCred issues one leg credential. A v4 listener uses a single REALITY
// key pair for all legs it receives, so pass its receiver block for each leg.
// Each new leg has its own short ID and client UUID.
func NewLinkCred(protocol string, port int, congestion string, receiver *Reality) (LinkCred, error) {
	c := LinkCred{Protocol: protocol, Port: port}
	if port < 1 || port > 65535 {
		return LinkCred{}, errors.New("invalid leg port")
	}
	switch protocol {
	case "shadowsocks":
		c.Psk, c.Method = randomString(32, base64.StdEncoding), ssMethod
	case "vless":
		var r Reality
		if receiver == nil {
			var err error
			r, err = NewRealityReceiver()
			if err != nil {
				return LinkCred{}, err
			}
		} else {
			r = *receiver
		}
		r.ShortID = NewShortID()
		id, err := uuid.NewRandom()
		if err != nil {
			return LinkCred{}, fmt.Errorf("issue leg UUID: %w", err)
		}
		c.UUID, c.Reality = id.String(), &r
	case "hy2", "tuic":
		if protocol == "hy2" {
			c.AuthPassword = randomString(24, base64.RawURLEncoding)
			c.ObfsPassword = randomString(16, base64.RawURLEncoding)
		} else {
			if congestion == "" {
				congestion = defaultCongestion
			}
			if !validCongestion(congestion) {
				return LinkCred{}, errors.New("unknown TUIC congestion control")
			}
			id, err := uuid.NewRandom()
			if err != nil {
				return LinkCred{}, fmt.Errorf("issue leg UUID: %w", err)
			}
			c.UUID, c.Password, c.Congestion = id.String(), randomString(24, base64.RawURLEncoding), congestion
		}
		tls, err := newLinkTLS(time.Now())
		if err != nil {
			return LinkCred{}, err
		}
		c.TLS = tls
	default:
		return LinkCred{}, errors.New("unknown cascade link cell")
	}
	return c, nil
}

// NewRealityReceiver issues the key pair for a single receiving node.
func NewRealityReceiver() (Reality, error) {
	pair, err := x25519Pair(base64.RawURLEncoding)
	if err != nil {
		return Reality{}, err
	}
	return Reality{PrivateKey: pair.PrivateKey, PublicKey: pair.PublicKey, ServerName: RealityName, Dest: RealityName + ":443"}, nil
}

// NewShortID issues the short ID for a single leg on a REALITY listener.
func NewShortID() string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}

func x25519Pair(encoding *base64.Encoding) (TunnelEnd, error) {
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return TunnelEnd{}, fmt.Errorf("issue X25519 pair: %w", err)
	}
	return TunnelEnd{PrivateKey: encoding.EncodeToString(key.Bytes()), PublicKey: encoding.EncodeToString(key.PublicKey().Bytes())}, nil
}

func randomString(n int, encoding *base64.Encoding) string {
	raw := make([]byte, n)
	_, _ = rand.Read(raw)
	return encoding.EncodeToString(raw)
}

func newLinkTLS(now time.Time) (*LinkTLS, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, fmt.Errorf("issue QUIC leg key: %w", err)
	}
	var serialBytes [16]byte
	_, _ = rand.Read(serialBytes[:])
	serialBytes[0] &= 0x7f
	serial := new(big.Int).SetBytes(serialBytes[:])
	if serial.Sign() == 0 {
		serial.SetInt64(1)
	}
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: TLSName},
		DNSNames:              []string{TLSName},
		NotBefore:             now,
		NotAfter:              now.Add(10 * 365 * 24 * time.Hour),
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	cert, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("issue QUIC leg certificate: %w", err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("encode QUIC leg key: %w", err)
	}
	return &LinkTLS{
		CertPem: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert})),
		KeyPem:  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})),
	}, nil
}

// NewTunnelCred issues one AWG leg tunnel. Both nodes use the same obfuscation
// and hold their own X25519 key pair.
func NewTunnelCred() (TunnelCred, error) {
	from, err := x25519Pair(base64.StdEncoding)
	if err != nil {
		return TunnelCred{}, err
	}
	to, err := x25519Pair(base64.StdEncoding)
	if err != nil {
		return TunnelCred{}, err
	}
	o, err := tunnelObfuscation()
	if err != nil {
		return TunnelCred{}, err
	}
	return TunnelCred{From: from, To: to, Obfuscation: o}, nil
}

func tunnelObfuscation() (Obfuscation, error) {
	var o Obfuscation
	var err error
	for _, r := range []struct {
		dst      *int64
		min, max int64
	}{
		{&o.Jc, 3, 8}, {&o.Jmin, 64, 256}, {&o.S1, 16, 64}, {&o.S2, 16, 64},
		{&o.S3, 8, 64}, {&o.S4, 1, 32},
	} {
		*r.dst, err = between(r.min, r.max)
		if err != nil {
			return Obfuscation{}, err
		}
	}
	o.Jmax, err = between(o.Jmin+64, o.Jmin+512)
	if err != nil {
		return Obfuscation{}, err
	}
	used := make(map[int64]struct{}, 4)
	for _, header := range []*int64{&o.H1, &o.H2, &o.H3, &o.H4} {
		for {
			n, err := between(5, 1<<31-1)
			if err != nil {
				return Obfuscation{}, err
			}
			if _, ok := used[n]; !ok {
				used[n], *header = struct{}{}, n
				break
			}
		}
	}
	return o, nil
}

// between uses inclusive bounds like the corresponding stored geometry ranges.
func between(minimum, maximum int64) (int64, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(maximum-minimum+1))
	if err != nil {
		return 0, fmt.Errorf("issue AWG tunnel obfuscation: %w", err)
	}
	return minimum + n.Int64(), nil
}
