package awgdevices

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/netip"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/awgprofile"
)

// Use the effective agent settings. The two generations have different
// ordered fields. Never use the 1.x settings as a fallback for a 3.1 binding.
func bindingDigest(b catalog.PushedBinding, devices []Device, geometry *awgprofile.Geometry3) (string, error) {
	generation := int16(1)
	if b.AwgProtocol != nil {
		generation = *b.AwgProtocol
	}
	if (generation != 1 && generation != 3) || (generation == 3) != (geometry != nil) || b.Port < 1 || b.Port > 65535 {
		return "", ErrInvalid
	}
	if len(b.Overrides) != 0 && string(b.Overrides) != "null" && string(b.Overrides) != "{}" {
		return "", ErrInvalid
	}
	var cfg struct {
		ServerPublicKey string
		Subnet          string
		Obfuscation     map[string]json.RawMessage
	}
	if json.Unmarshal(b.Config, &cfg) != nil || !validPublicKey(cfg.ServerPublicKey) {
		return "", ErrInvalid
	}
	pool, ok := peerPool(cfg.Subnet)
	if !ok {
		return "", ErrInvalid
	}
	for _, d := range devices {
		if !pool.permits(d.PeerIP) || d.PublicKey == cfg.ServerPublicKey {
			return "", ErrInvalid
		}
	}
	values := []any{generation, b.Port, cfg.ServerPublicKey, netip.PrefixFrom(pool.gateway, pool.network.Bits()).String()}
	if geometry != nil {
		return hashBinding(append(values, geometry.Shape...))
	}
	for _, k := range []string{"jc", "jmin", "jmax", "s1", "s2", "s3", "s4", "h1", "h2", "h3", "h4"} {
		var v uint32
		raw, exists := cfg.Obfuscation[k]
		if !exists && (k == "s3" || k == "s4") {
			values = append(values, v)
			continue
		}
		if string(raw) == "null" || json.Unmarshal(raw, &v) != nil {
			return "", ErrInvalid
		}
		values = append(values, v)
		delete(cfg.Obfuscation, k)
	}
	for _, k := range []string{"i1", "i2", "i3", "i4", "i5"} {
		var v string
		if raw, exists := cfg.Obfuscation[k]; exists && (string(raw) == "null" || json.Unmarshal(raw, &v) != nil) {
			return "", ErrInvalid
		}
		values = append(values, v)
		delete(cfg.Obfuscation, k)
	}
	if len(cfg.Obfuscation) > 0 {
		return "", ErrInvalid
	}
	return hashBinding(values)
}

func hashBinding(values []any) (string, error) {
	raw, err := json.Marshal(values)
	if err != nil {
		return "", ErrInvalid
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
