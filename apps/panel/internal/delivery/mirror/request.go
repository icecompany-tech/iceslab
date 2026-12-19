package mirror

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf16"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

// ClientRequest contains only the request inputs consumed by the operator renderer.
type ClientRequest struct {
	Protocols                         []string
	Format, Client, UserAgent, Accept string
	Template                          *string // explicit names get a different missing-template result from an SRR
	Bundle, Routing                   string
	Node                              *string // stable endpoint ID, or its display name
	Fragment                          *bool   // nil uses the panel setting
	TopN                              int     // zero leaves the pool unchanged
	ClientCountry                     string  // resolved by the trusted HTTP edge
}

func supportedFormats() []string {
	return []string{
		"plain", "raw", "json", "clash", "mihomo", "stash", "clash-legacy", "singbox",
		"wgconf", "amneziavpn", "xrayjson", "xrayjson-array", "xkeen", "outline", "surge", "quantumultx", "loon",
	}
}

func jsSpace(r rune) bool {
	return (r >= 9 && r <= 13) || r == 0xfeff || r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Zs, r)
}

func (r *ClientRequest) validate() error {
	r.Protocols = slices.Clone(r.Protocols)
	if r.Client != "" {
		switch r.Client {
		case "mihomo", "stash", "clash", "singbox", "json", "raw":
			r.Format = r.Client
		case "base64":
			r.Format = "plain"
		default:
			return fmt.Errorf("resolve subscription request: %w", kernel.Refuse("UNKNOWN_CLIENT", "unknown subscription client"))
		}
	}
	if r.Format != "" && !slices.Contains(supportedFormats(), r.Format) {
		return fmt.Errorf("resolve subscription request: %w", kernel.Refuse("UNKNOWN_FORMAT", "unknown subscription format"))
	}
	if r.Template != nil {
		name := strings.TrimFunc(*r.Template, jsSpace)
		if name == "" || len(utf16.Encode([]rune(name))) > 64 {
			return fmt.Errorf("resolve subscription request: %w", kernel.Refuse("VALIDATION_ERROR", "invalid subscription template name"))
		}
		r.Template = &name
	}
	if r.Node != nil && (*r.Node == "" || len(utf16.Encode([]rune(*r.Node))) > 64) {
		return fmt.Errorf("resolve subscription request: %w", kernel.Refuse("VALIDATION_ERROR", "invalid subscription node"))
	}
	switch r.Bundle {
	case "", "selector", "url-test", "balancer", "flat":
	default:
		return fmt.Errorf("resolve subscription request: %w", kernel.Refuse("VALIDATION_ERROR", "invalid bundle"))
	}
	switch r.Routing {
	case "", "proxy-all", "cn-split", "ru-split":
	default:
		return fmt.Errorf("resolve subscription request: %w", kernel.Refuse("VALIDATION_ERROR", "invalid routing preset"))
	}
	return nil
}

type templateKey struct{ format, name string }
type frameLoader func() (*render.ConfigFrame, error)

func unavailableFrame(err error) frameLoader {
	return func() (*render.ConfigFrame, error) { return nil, err }
}

type requestIndex struct {
	templateNames  map[snapshot.TemplateKey]struct{}
	extendedFrames bool
	defaultFormat  string
	rules          []requestRule
	frames         map[templateKey]frameLoader
}

func indexPolicy(settings *snapshot.DirectSettings) *requestIndex {
	if settings == nil || settings.Full == nil || settings.Full.RequestPolicy == nil {
		return nil
	}
	p := settings.Full.RequestPolicy
	index := &requestIndex{extendedFrames: p.ExtendedFrames, templateNames: p.TemplateNames, defaultFormat: p.DefaultFormat, rules: indexRequestRules(p), frames: make(map[templateKey]frameLoader)}
	for _, format := range supportedFormats() {
		typ := templateType(format)
		if typ == "" {
			continue
		}
		for name, t := range p.Templates[typ] {
			index.frames[templateKey{typ, name}] = sync.OnceValues(func() (*render.ConfigFrame, error) {
				if t.Unavailable {
					return nil, ErrTemplateUnavailable
				}
				frame, err := render.ParseConfigFrame(format, t.Body)
				if err != nil {
					return nil, ErrTemplateUnavailable
				}
				return frame, nil
			})
		}
	}
	return index
}

var ErrTemplateUnavailable = errors.New("saved subscription template could not be rendered")

func (s Subscriber) selectFormat(r ClientRequest) (string, string, error) {
	if r.Format != "" {
		return r.Format, "", nil
	}
	index := s.policy
	if r.UserAgent != "" {
		if index == nil {
			return "", "", ErrConfigUnavailable
		}
		var inputs [2][]rune
		for _, rule := range index.rules {
			if rule.unavailable {
				return "", "", ErrRuleUnavailable
			}
			slot := 0
			if rule.fold {
				slot = 1
			}
			if inputs[slot] == nil {
				inputs[slot] = ruleInput(r.UserAgent, rule.fold)
			}
			if matchesRule(rule.program, inputs[slot]) {
				if slices.Contains(supportedFormats(), rule.format) {
					return rule.format, rule.template, nil
				}
				break
			}
		}
	}
	if strings.Contains(strings.ToLower(r.Accept), "application/json") {
		return "json", "", nil
	}
	if index == nil {
		return "", "", ErrConfigUnavailable
	}
	return index.defaultFormat, "", nil
}

// A URL selects the dialect, while the active catalog is keyed by the stored type.
func templateType(format string) string {
	switch format {
	case "mihomo", "singbox", "stash":
		return format
	case "clash-legacy":
		return "clash"
	case "xrayjson":
		return "xray-json"
	case "xrayjson-array":
		return "xray-json-array"
	default:
		return ""
	}
}

func extendedFormat(format string) bool {
	return format != "singbox" && format != "mihomo" && templateType(format) != ""
}

// selectFrame checks the requested name before account status. Loading its
// contents is deferred until an active account needs the configuration.
func (s Subscriber) selectFrame(format, fromRule string, explicit *string) (frameLoader, error) {
	typ := templateType(format)
	if typ == "" {
		if explicit != nil {
			return nil, fmt.Errorf("resolve subscription request: %w", kernel.Refuse("TEMPLATE_NOT_FOR_FORMAT", "the "+format+" format takes no template"))
		}
		return nil, nil
	}
	if extendedFormat(format) && (s.policy == nil || !s.policy.extendedFrames) {
		// An older producer can establish existence (and therefore the order
		// of refusal), but never the new format's per-host permissions.
		if explicit == nil || *explicit == "Default" {
			return nil, nil
		}
		if s.policy == nil || s.policy.templateNames == nil {
			return nil, ErrConfigUnavailable
		}
		if _, ok := s.policy.templateNames[snapshot.TemplateKey{Type: typ, Name: *explicit}]; !ok {
			return nil, fmt.Errorf("resolve subscription request: %w", kernel.Refuse("TEMPLATE_NOT_FOUND", "no "+typ+" template with the requested name"))
		}
		return nil, nil
	}
	if s.policy == nil {
		// Prior producers could attest only to the presence of an override.
		if explicit != nil && *explicit != "Default" {
			return nil, ErrConfigUnavailable
		}
		if s.settings == nil || s.settings.Full == nil {
			return unavailableFrame(ErrConfigUnavailable), nil
		}
		f := s.settings.Full
		if (format == "mihomo" && f.MihomoDefaultOverride) || (format == "singbox" && f.SingboxDefaultOverride) {
			return unavailableFrame(ErrTemplateOverride), nil
		}
		return nil, nil
	}
	name := fromRule
	if explicit != nil {
		name = *explicit
	}
	if name == "" {
		name = "Default"
	}
	frame := s.policy.frames[templateKey{typ, name}]
	if frame == nil && name != "Default" {
		if explicit != nil {
			return nil, fmt.Errorf("resolve subscription request: %w", kernel.Refuse("TEMPLATE_NOT_FOUND", "no "+typ+" template with the requested name"))
		}
		frame = s.policy.frames[templateKey{typ, "Default"}]
	}
	if frame == nil {
		f := s.settings.Full
		if format == "singbox" && f.SingboxDefaultOverride || format == "mihomo" && f.MihomoDefaultOverride {
			return unavailableFrame(ErrTemplateUnavailable), nil
		}
		return nil, nil
	}
	return frame, nil
}

func showsDescription(ua string) bool {
	for _, prefix := range []string{"FlClashX/", "FlClash X/", "Flowvy/", "prizrak-box/", "koala-clash/", "Happ/", "INCY/"} {
		if strings.HasPrefix(ua, prefix) {
			return true
		}
	}
	return false
}
