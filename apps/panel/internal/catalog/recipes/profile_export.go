package recipes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf16"

	"github.com/google/uuid"
	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
)

type profileRecipeReader interface {
	List(context.Context, catalog.ProfileFilter) ([]catalog.Profile, error)
}

var ErrInvalidProfileID = errors.New("invalid profile id")

var exportFields = map[string]func(map[string]any) any{
	"hyObfsPassword":  func(c map[string]any) any { return c["obfsPassword"] },
	"hyMasqueradeUrl": func(c map[string]any) any { return c["masqueradeUrl"] },
	"hyBrutalUp":      func(c map[string]any) any { return c["brutalUpMbps"] },
	"hyBrutalDown":    func(c map[string]any) any { return c["brutalDownMbps"] },
	"hyPortHopStart":  func(c map[string]any) any { return c["portHoppingStart"] },
	"hyPortHopEnd":    func(c map[string]any) any { return c["portHoppingEnd"] },
	"xraySubprotocol": func(c map[string]any) any {
		if v, ok := c["subprotocol"].(string); ok && v != "" {
			return v
		}
		return "vless"
	},
	"xraySecurity": func(c map[string]any) any { return c["security"] },
	"xrayFlow":     func(c map[string]any) any { return c["flow"] },
	"xrayNetwork":  func(c map[string]any) any { return c["network"] },
	"xrayDest":     func(c map[string]any) any { return c["realityDest"] },
	"xrayServerNames": func(c map[string]any) any {
		if v, ok := c["realityServerNames"].([]any); ok {
			out := make([]string, 0, len(v))
			for _, x := range v {
				if s, ok := x.(string); ok {
					out = append(out, s)
				}
			}
			if len(out) > 0 {
				return strings.Join(out, ", ")
			}
		}
		return nil
	},
	"xrayFingerprint":    func(c map[string]any) any { return c["fingerprint"] },
	"xrayServiceName":    func(c map[string]any) any { return c["serviceName"] },
	"xrayPath":           func(c map[string]any) any { return c["path"] },
	"awgPreset":          func(map[string]any) any { return "custom" },
	"awgSubnet":          func(c map[string]any) any { return c["subnet"] },
	"awgJc":              func(c map[string]any) any { return obfuscationValue(c, "jc") },
	"awgJmin":            func(c map[string]any) any { return obfuscationValue(c, "jmin") },
	"awgJmax":            func(c map[string]any) any { return obfuscationValue(c, "jmax") },
	"awgS1":              func(c map[string]any) any { return obfuscationValue(c, "s1") },
	"awgS2":              func(c map[string]any) any { return obfuscationValue(c, "s2") },
	"awgS3":              func(c map[string]any) any { return obfuscationValue(c, "s3") },
	"awgS4":              func(c map[string]any) any { return obfuscationValue(c, "s4") },
	"awgH1":              func(c map[string]any) any { return obfuscationValue(c, "h1") },
	"awgH2":              func(c map[string]any) any { return obfuscationValue(c, "h2") },
	"awgH3":              func(c map[string]any) any { return obfuscationValue(c, "h3") },
	"awgH4":              func(c map[string]any) any { return obfuscationValue(c, "h4") },
	"naiveMasquerade":    func(c map[string]any) any { return c["masqueradeRoot"] },
	"ssMethod":           func(c map[string]any) any { return c["method"] },
	"mtgDomain":          func(c map[string]any) any { return c["domain"] },
	"mieruMtu":           func(c map[string]any) any { return c["mtu"] },
	"tuicCongestion":     func(c map[string]any) any { return c["congestionControl"] },
	"anytlsServerName":   func(c map[string]any) any { return c["serverName"] },
	"shadowtlsHandshake": func(c map[string]any) any { return c["handshake"] },
	"shadowtlsSsMethod":  func(c map[string]any) any { return c["ssMethod"] },
}

func obfuscationValue(c map[string]any, key string) any {
	if o, ok := c["obfuscation"].(map[string]any); ok {
		return o[key]
	}
	return nil
}

func recipeSlug(name, id string) string {
	s := strings.Trim(name, " ")
	s = regexp.MustCompile(`[^a-zA-Z0-9]+`).ReplaceAllString(strings.ToLower(s), "-")
	s = strings.Trim(s, "-")
	if len(s) > 64 {
		s = strings.TrimRight(s[:64], "-")
	}
	if s == "" || (s[0] < 'a' || s[0] > 'z') && (s[0] < '0' || s[0] > '9') {
		return "profile-" + id[:8]
	}
	return s
}

func utf16Prefix(s string, max int) string {
	if len(utf16.Encode([]rune(s))) <= max {
		return s
	}
	out := []rune{}
	n := 0
	for _, r := range s {
		units := 1
		if r > 0xffff {
			units = 2
		}
		if n+units > max {
			break
		}
		out = append(out, r)
		n += units
	}
	return string(out)
}

func profileRecipe(p catalog.Profile) (RegistryRecipe, error) {
	var cfg map[string]any
	if len(p.Config) != 0 && string(p.Config) != "null" {
		if err := json.Unmarshal(p.Config, &cfg); err != nil {
			return nil, fmt.Errorf("decode profile config: %w", err)
		}
	}
	if cfg == nil {
		cfg = map[string]any{}
	}
	allow, err := loadRecipeSnapshot()
	if err != nil {
		return nil, err
	}
	fields := map[string]struct{}{}
	randomized := map[string]any{}
	for _, r := range allow.Recipes {
		if r["protocol"] != p.Protocol {
			continue
		}
		if apply, ok := r["apply"].(map[string]any); ok {
			for k := range apply {
				fields[k] = struct{}{}
			}
		}
		if rows, ok := r["randomize"].([]any); ok {
			for _, raw := range rows {
				if m, ok := raw.(map[string]any); ok {
					if f, ok := m["field"].(string); ok {
						randomized[f] = m["kind"]
					}
				}
			}
		}
	}
	apply := map[string]any{}
	randomize := make([]any, 0)
	for field := range fields {
		read, ok := exportFields[field]
		if !ok {
			continue
		}
		value := read(cfg)
		if value == nil {
			continue
		}
		if kind, ok := randomized[field]; ok {
			randomize = append(randomize, map[string]any{"field": field, "kind": kind})
			continue
		}
		apply[field] = value
	}
	engine := catalog.EffectiveEngine(p.Protocol, p.Engine)
	description := p.Name
	if p.Description != nil && strings.TrimSpace(*p.Description) != "" {
		description = strings.TrimSpace(*p.Description)
	}
	engineLabel := "native"
	if engine == "singbox" {
		engineLabel = "singbox"
	}
	result := RegistryRecipe{"schemaVersion": 2, "id": recipeSlug(p.Name, p.ID.String()), "engine": engineLabel, "protocol": p.Protocol, "emoji": "⭐", "name": utf16Prefix(p.Name, 80), "description": utf16Prefix(description, 200), "details": utf16Prefix(description, 2000), "dpiResistance": float64(3), "speed": float64(3), "apply": apply}
	if sub, ok := cfg["subprotocol"].(string); ok && p.Protocol == "xray" && sub != "" {
		result["subprotocol"] = sub
	}
	if len(randomize) > 0 {
		result["randomize"] = randomize
	}
	return result, nil
}

func (s *Store) ProfileRecipe(ctx context.Context, reader profileRecipeReader, id string) (RegistryRecipe, bool, error) {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return nil, false, ErrInvalidProfileID
	}
	rows, err := reader.List(ctx, catalog.ProfileFilter{ProfileID: &parsed})
	if err != nil {
		return nil, false, err
	}
	if len(rows) == 0 {
		return nil, false, nil
	}
	recipe, err := profileRecipe(rows[0])
	return recipe, err == nil, err
}
