package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"strings"
	"time"

	wire "github.com/icecompany-tech/iceslab/apps/node/internal/grewire"
)

// checkGREMultiProtocol is independent of the baseline SS2022 check. A binary
// missing even one new profile can still serve the existing SS2022 path.
func checkGREMultiProtocol(ctx context.Context, binary string, run func(context.Context, string, string, ...string) ([]byte, error)) bool {
	cert, key, err := greProbeTLSIdentity()
	if err != nil {
		return false
	}
	material := wire.ChainGRETunnel{Iface: "gre-l4095", LocalInnerCIDR: "172.23.197.1/32", RemoteInner: "172.23.197.2"}
	for _, protocol := range []string{"vless", "hysteria2", "tuic"} {
		for _, terminal := range []bool{false, true} {
			raw, err := json.Marshal(greProbeDrawing(protocol, terminal, cert, key, material))
			if err != nil || checkGREEngineDrawing(raw, material, terminal, true) != nil {
				return false
			}
			if _, err := run(ctx, binary, string(raw), "check", "-c", "/dev/stdin"); err != nil {
				return false
			}
		}
	}
	return true
}

// These credentials live only in memory for config checking. Startup never
// connects to the probe addresses or creates listeners with this identity.
func greProbeTLSIdentity() ([]string, []string, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	now := time.Now()
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{greTLSName}, NotBefore: now.Add(-time.Minute),
		NotAfter: now.Add(time.Hour), BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	lines := func(kind string, data []byte) []string {
		return strings.Split(strings.TrimSpace(string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: data}))), "\n")
	}
	return lines("CERTIFICATE", der), lines("PRIVATE KEY", keyDER), nil
}

func greProbeDrawing(protocol string, terminal bool, cert, key []string, material wire.ChainGRETunnel) map[string]any {
	const testID = "12111111-1111-4111-8111-111111111111"
	const testPassword = "synthetic-gre-probe"
	local, _, _ := strings.Cut(material.LocalInnerCIDR, "/")
	security := map[string]any{"enabled": true, "server_name": greTLSName, "certificate": cert}
	peer := map[string]any{"type": protocol, "tag": "link", "tls": security}
	user := peer
	var inbound, outbound map[string]any
	if terminal {
		security["key"] = key
		peer["listen"], peer["listen_port"] = local, 27003
		user = map[string]any{}
		peer["users"] = []any{user}
		inbound, outbound = peer, map[string]any{"type": "direct", "tag": "exit"}
	} else {
		security["insecure"] = false
		peer["server"], peer["server_port"] = material.RemoteInner, 27003
		peer["bind_interface"], peer["inet4_bind_address"] = material.Iface, local
		inbound = map[string]any{"type": "socks", "tag": "local", "listen": "127.0.0.1", "listen_port": 26001,
			"users": []any{map[string]any{"username": "probe", "password": testPassword}}}
		outbound = peer
	}
	switch protocol {
	case "vless":
		user["uuid"] = testID
	case "hysteria2":
		user["password"] = testPassword
		peer["obfs"] = map[string]string{"type": "salamander", "password": testPassword}
	case "tuic":
		user["uuid"], user["password"] = testID, testPassword
		peer["congestion_control"] = "bbr"
	}
	return map[string]any{"inbounds": []any{inbound}, "outbounds": []any{outbound}, "route": map[string]any{"final": outbound["tag"]}}
}
