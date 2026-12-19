package chainconfig

import (
	"bytes"
	"crypto/ecdh"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/contract/linkmaterial"
)

func TestMintedLinksReadByChainRenderer(t *testing.T) {
	for _, protocol := range []string{"vless", "shadowsocks", "hy2", "tuic"} {
		t.Run(protocol, func(t *testing.T) {
			const port = 24001
			minted, err := linkmaterial.NewLinkCred(protocol, port, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(minted)
			if err != nil {
				t.Fatal(err)
			}
			link := ParseLinkCred(raw)
			if link == nil || !reflect.DeepEqual(*link, minted) || link.Port != port {
				t.Fatal("the persisted link did not roundtrip")
			}
			if _, err := legOutbound("leg", "example.test", *link); err != nil {
				t.Fatal(err)
			}
			switch protocol {
			case "vless":
				if id, err := uuid.Parse(link.UUID); err != nil || id.Version() != 4 {
					t.Fatal("invalid VLESS client identity")
				}
				r := link.Reality
				assertX25519(t, base64.RawURLEncoding, r.PrivateKey, r.PublicKey)
				short, err := hex.DecodeString(r.ShortID)
				if err != nil || len(short) != 8 || r.ServerName != linkmaterial.RealityName || r.Dest != r.ServerName+":443" {
					t.Fatal("invalid VLESS listener details")
				}
			case "shadowsocks":
				if raw, err := base64.StdEncoding.DecodeString(link.Psk); err != nil || len(raw) != 32 || link.Method != "2022-blake3-aes-256-gcm" {
					t.Fatal("invalid Shadowsocks credential")
				}
			case "hy2":
				assertURLSecret(t, link.AuthPassword, 24)
				assertURLSecret(t, link.ObfsPassword, 16)
				assertPinnedLeaf(t, link.TLS)
			case "tuic":
				if id, err := uuid.Parse(link.UUID); err != nil || id.Version() != 4 || link.Congestion != "bbr" {
					t.Fatal("invalid TUIC client options")
				}
				assertURLSecret(t, link.Password, 24)
				assertPinnedLeaf(t, link.TLS)
			}
		})
	}
}

func TestMintedLegsShareOneRealityReceiver(t *testing.T) {
	receiver, err := linkmaterial.NewRealityReceiver()
	if err != nil {
		t.Fatal(err)
	}
	first, err := linkmaterial.NewLinkCred("vless", 24000, "", &receiver)
	if err != nil {
		t.Fatal(err)
	}
	second, err := linkmaterial.NewLinkCred("vless", 24000, "", &receiver)
	if err != nil {
		t.Fatal(err)
	}
	if first.Reality.PublicKey != receiver.PublicKey || second.Reality.PrivateKey != receiver.PrivateKey ||
		first.Reality.ShortID == second.Reality.ShortID || first.UUID == second.UUID || receiver.ShortID != "" {
		t.Fatal("legs must share the receiver key and keep distinct dial credentials")
	}
}

func TestMintedTunnelReadsAndRenders(t *testing.T) {
	minted, err := linkmaterial.NewTunnelCred()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(minted)
	if err != nil {
		t.Fatal(err)
	}
	got := ParseTunnelCred(raw)
	if got == nil || *got != minted {
		t.Fatal("the persisted tunnel did not roundtrip")
	}
	assertX25519(t, base64.StdEncoding, got.From.PrivateKey, got.From.PublicKey)
	assertX25519(t, base64.StdEncoding, got.To.PrivateKey, got.To.PublicKey)
	geo := got.Obfuscation
	if got.From.PublicKey == got.To.PublicKey || geo.Jc < 3 || geo.Jc > 8 || geo.Jmin < 64 || geo.Jmin > 256 ||
		geo.Jmax-geo.Jmin < 64 || geo.Jmax-geo.Jmin > 512 || geo.S1 < 16 || geo.S1 > 64 || geo.S2 < 16 || geo.S2 > 64 ||
		geo.S1+56 == geo.S2 || geo.S3 < 8 || geo.S3 > 64 || geo.S4 < 1 || geo.S4 > 32 {
		t.Fatal("invalid AWG tunnel geometry")
	}
	seen := map[int64]bool{}
	for _, h := range []int64{geo.H1, geo.H2, geo.H3, geo.H4} {
		if h < 5 || h >= 1<<31 || seen[h] {
			t.Fatal("invalid or repeated AWG header")
		}
		seen[h] = true
	}
	tunnel := Tunnel{Index: 0, Port: 27000, Cred: *got}
	for _, end := range []string{"from", "to"} {
		if _, err := TunnelConf(tunnel, end, "example.test"); err != nil {
			t.Fatal(err)
		}
	}
}

func assertURLSecret(t *testing.T, encoded string, length int) {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || len(raw) != length {
		t.Fatal("unexpected URL-safe credential length or encoding")
	}
}

func assertPinnedLeaf(t *testing.T, material *LinkTLS) {
	t.Helper()
	pair, err := tls.X509KeyPair([]byte(material.CertPem), []byte(material.KeyPem))
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: linkTLSName, Roots: roots}); err != nil || leaf.IsCA {
		t.Fatal("the QUIC leg certificate failed verification as a pinned server leaf")
	}
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: "wrong.example", Roots: roots}); err == nil {
		t.Fatal("the pinned certificate must still verify the server name")
	}
}

func assertX25519(t *testing.T, encoding *base64.Encoding, private, public string) {
	t.Helper()
	rawPrivate, e1 := encoding.DecodeString(private)
	rawPublic, e2 := encoding.DecodeString(public)
	key, e3 := ecdh.X25519().NewPrivateKey(rawPrivate)
	if e1 != nil || e2 != nil || e3 != nil || !bytes.Equal(key.PublicKey().Bytes(), rawPublic) {
		t.Fatal("invalid X25519 keypair")
	}
}
