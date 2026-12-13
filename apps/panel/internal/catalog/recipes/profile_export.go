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

func exportField(field string, c map[string]any) any {
	switch field {
	case "hyObfsPassword":
		return c["obfsPassword"]
	case "hyMasqueradeUrl":
		return c["masqueradeUrl"]
	case "hyBrutalUp":
		return c["brutalUpMbps"]
	case "hyBrutalDown":
		return c["brutalDownMbps"]
	case "hyPortHopStart":
		return c["portHoppingStart"]
	case "hyPortHopEnd":
		return c["portHoppingEnd"]
	case "xraySubprotocol":
		if v, ok := c["subprotocol"].(string); ok && v != "" {
			return v
		}
		return "vless"
	case "xraySecurity":
		return c["security"]
	case "xrayFlow":
		return c["flow"]
	case "xrayNetwork":
		return c["network"]
	case "xrayDest":
		return c["realityDest"]
	case "xrayServerNames":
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
	case "xrayFingerprint":
		return c["fingerprint"]
	case "xrayServiceName":
		return c["serviceName"]
	case "xrayPath":
		return c["path"]
	case "awgPreset":
		return "custom"
	case "awgSubnet":
		return c["subnet"]
	case "awgJc":
		return obfuscationValue(c, "jc")
	case "awgJmin":
		return obfuscationValue(c, "jmin")
	case "awgJmax":
		return obfuscationValue(c, "jmax")
	case "awgS1":
		return obfuscationValue(c, "s1")
	case "awgS2":
		return obfuscationValue(c, "s2")
	case "awgS3":
		return obfuscationValue(c, "s3")
	case "awgS4":
		return obfuscationValue(c, "s4")
	case "awgH1":
		return obfuscationValue(c, "h1")
	case "awgH2":
		return obfuscationValue(c, "h2")
	case "awgH3":
		return obfuscationValue(c, "h3")
	case "awgH4":
		return obfuscationValue(c, "h4")
	case "naiveMasquerade":
		return c["masqueradeRoot"]
	case "ssMethod":
		return c["method"]
	case "mtgDomain":
		return c["domain"]
	case "mieruMtu":
		return c["mtu"]
	case "tuicCongestion":
		return c["congestionControl"]
	case "anytlsServerName":
		return c["serverName"]
	case "shadowtlsHandshake":
		return c["handshake"]
	case "shadowtlsSsMethod":
		return c["ssMethod"]
	}
	return nil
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
		value := exportField(field, cfg)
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
		return nil, false, fmt.Errorf("read profile recipe: %w", err)
	}
	if len(rows) == 0 {
		return nil, false, nil
	}
	recipe, err := profileRecipe(rows[0])
	return recipe, err == nil, err
}
