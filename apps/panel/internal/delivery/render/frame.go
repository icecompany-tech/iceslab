package render

import (
	"errors"
	"unicode/utf8"
)

// ConfigFrame is a parsed operator template. Builders leave it immutable so the
// same frame can serve multiple subscriptions.
type ConfigFrame struct {
	format        string
	jsonRoot      frameObject
	mihomo        *mihomoFrame
	includeHidden bool
	routing       bool
}

// IncludesHidden reports the top-level operator opt-in for this format.
// The caller still checks subscriber access to each candidate.
func (f *ConfigFrame) IncludesHidden() bool {
	return f != nil && f.includeHidden
}

// UsesDomainLists is true for the built-in Mihomo frame and for a saved
// frame that has a rules slot and explicitly imports the panel preset.
func (f *ConfigFrame) UsesDomainLists() bool {
	return f == nil || (f.mihomo != nil && f.mihomo.routing && f.mihomo.root.get("rules") != nil) || ((f.format == "xrayjson" || f.format == "xrayjson-array") && f.routing)
}

// ParseConfigFrame reads a saved template's body. A nil frame in ConfigOptions
// selects the built-in Default, which also supports the bundle query option.
func ParseConfigFrame(format, body string) (*ConfigFrame, error) {
	const maxUnits = 256 * 1024 // Zod's string.max counts JavaScript UTF-16 units.
	if len(body) > 3*maxUnits || !utf8.ValidString(body) {
		return nil, errors.New("invalid configuration template body")
	}
	units := 0
	for _, r := range body {
		units++
		if r > 0xffff {
			units++
		}
		if units > maxUnits {
			return nil, errors.New("configuration template exceeds size limit")
		}
	}
	switch format {
	case "mihomo", "clash", "stash", "clash-legacy":
		if format == "clash" {
			format = "mihomo"
		}
		m, err := parseMihomoFrame(body)
		if err != nil {
			return nil, err
		}
		return &ConfigFrame{format: format, mihomo: m, includeHidden: m.includeHiddenHosts}, nil
	case "singbox", "xrayjson", "xrayjson-array":
		root, err := parseFrameObject(body)
		if err != nil {
			return nil, err
		}
		frame := &ConfigFrame{format: format, jsonRoot: root}
		metadata, exists := root.get("iceslab")
		if !exists {
			return frame, nil
		}
		service, ok := metadata.(frameObject)
		if !ok {
			return nil, errors.New("invalid configuration template metadata")
		}
		for _, field := range service {
			switch field.key {
			case "routing":
				if field.value != "preset" {
					return nil, errors.New("invalid template routing setting")
				}
				frame.routing = true
			case "includeHiddenHosts":
				hidden, ok := field.value.(bool)
				if !ok {
					return nil, errors.New("invalid template host visibility setting")
				}
				frame.includeHidden = hidden
			default:
				return nil, errors.New("unknown configuration template setting")
			}
		}
		return frame, nil
	default:
		return nil, errors.New("unsupported configuration template format")
	}
}
