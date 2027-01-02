package render

import (
	"bytes"
	"crypto/ecdh"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/awgprofile"
	"github.com/skip2/go-qrcode"
)

var errAWGDeviceExport = errors.New("invalid AWG device export material")

// DeviceExport returns the exact WireGuard configuration and a QR PNG of that
// same configuration. publicKey is the canonical client X25519 public key for
// PrivateKey; the server key remains the one in the already-authorized profile.
func (c AWGClient) DeviceExport(publicKey string) (string, []byte, error) {
	private, err := canonicalAWGPrivateKey(c.PrivateKey)
	if err != nil {
		return "", nil, errAWGDeviceExport
	}
	claimed, err := canonicalAWGPublicKey(publicKey)
	if err != nil || !bytes.Equal(private.PublicKey().Bytes(), claimed) {
		return "", nil, errAWGDeviceExport
	}
	if c.Profile == nil || canonicalAWGPublicKeyValue(c.Profile.ServerPublicKey) == nil || !safeAWGExportHost(c.Host) || !safeAWGExportName(c.Name) || c.Port <= 0 || c.Port > 65535 {
		return "", nil, errAWGDeviceExport
	}
	server, err := canonicalAWGPublicKey(c.Profile.ServerPublicKey)
	if err != nil || bytes.Equal(private.PublicKey().Bytes(), server) {
		return "", nil, errAWGDeviceExport
	}
	psk, enabled, err := c.presharedKey()
	if err != nil {
		return "", nil, errAWGDeviceExport
	}
	if enabled && bytes.Equal(psk, claimed) {
		return "", nil, errAWGDeviceExport
	}
	if c.Generation3 {
		if !validAWGGeneration3Profile(c.Profile) {
			return "", nil, errAWGDeviceExport
		}
	} else if len(c.Profile.Geometry3) > 0 && !bytes.Equal(c.Profile.Geometry3, []byte("null")) {
		return "", nil, errAWGDeviceExport
	}
	ip, parseErr := netip.ParseAddr(c.IP)
	if parseErr != nil || !ip.Is4() || ip.String() != c.IP {
		return "", nil, errAWGDeviceExport
	}
	conf, err := c.WGConf()
	if err != nil || !safeAWGExportText(conf) {
		return "", nil, errAWGDeviceExport
	}
	// Keep an integer scale even for dense 3.1 profiles. A fixed-size
	// bitmap can make adjacent modules different widths and break scans.
	const pixelsPerModule = 6
	png, err := qrcode.Encode(conf, qrcode.Medium, -pixelsPerModule)
	if err != nil {
		return "", nil, fmt.Errorf("encode AWG device QR: %w", err)
	}
	return conf, png, nil
}

func canonicalAWGPrivateKey(raw string) (*ecdh.PrivateKey, error) {
	decoded, err := base64.StdEncoding.Strict().DecodeString(raw)
	if err != nil || len(decoded) != 32 || bytes.Equal(decoded, make([]byte, 32)) || base64.StdEncoding.EncodeToString(decoded) != raw {
		return nil, errAWGDeviceExport
	}
	private, err := ecdh.X25519().NewPrivateKey(decoded)
	if err != nil {
		return nil, fmt.Errorf("create AWG private key: %w", err)
	}
	return private, nil
}

func canonicalAWGPublicKey(raw string) ([]byte, error) {
	decoded, err := base64.StdEncoding.Strict().DecodeString(raw)
	if err != nil || len(decoded) != 32 || bytes.Equal(decoded, make([]byte, 32)) || base64.StdEncoding.EncodeToString(decoded) != raw {
		return nil, errAWGDeviceExport
	}
	return decoded, nil
}

func canonicalAWGPublicKeyValue(raw string) []byte {
	decoded, err := canonicalAWGPublicKey(raw)
	if err != nil {
		return nil
	}
	return decoded
}

func validAWGGeneration3Profile(profile *AWGProfile) bool {
	if profile == nil || profile.GeometryHasExtra {
		return false
	}
	obfuscation, err := awgObject(profile.Obfuscation, false)
	if err != nil || len(obfuscation) != 0 {
		return false
	}
	_, err = awgprofile.ParseGeometry3(profile.Geometry3)
	return err == nil
}

func safeAWGExportHost(host string) bool {
	if host == "" || len(host) > 253 || !singleLine(host, 253) || strings.TrimSpace(host) != host {
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		return awgprofile.ValidEndpointIPv4(ip) && ip.String() == host
	}
	if numericOnlyHost(host) {
		return false
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			ch := label[i]
			if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' {
				continue
			}
			return false
		}
	}
	return true
}

func numericOnlyHost(host string) bool {
	for i := 0; i < len(host); i++ {
		if (host[i] >= '0' && host[i] <= '9') || host[i] == '.' {
			continue
		}
		return false
	}
	return true
}

func safeAWGExportName(name string) bool {
	return singleLine(name, 255) && strings.TrimSpace(name) == name
}

func safeAWGExportText(text string) bool {
	return text != "" && !strings.ContainsAny(text, "\x00\r")
}
