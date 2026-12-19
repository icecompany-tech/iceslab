package mirror_test

import (
	"errors"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func TestAdditionalTemplateNamesPrecedeStatusAndRenderer(t *testing.T) {
	s := fullConfigFixture()
	p := &snapshot.RequestPolicy{DefaultFormat: "raw", TemplateNames: map[snapshot.TemplateKey]struct{}{}}
	s.DirectSettings.Full.RequestPolicy = p
	m := mirror.New(kernel.FixedClock(at))
	formats := map[string]string{"stash": "stash", "clash-legacy": "clash", "xrayjson": "xray-json", "xrayjson-array": "xray-json-array"}
	for format, typ := range formats {
		p.TemplateNames[snapshot.TemplateKey{Type: typ, Name: format + " only"}] = struct{}{}
	}
	p.TemplateNames[snapshot.TemplateKey{Type: "stash", Name: " padded "}] = struct{}{}
	check := func(token, format string, name *string, code string, expected error) {
		t.Helper()
		body, err := m.RequestBody(token, mirror.ClientRequest{Format: format, Template: name})
		var refusal *kernel.Refusal
		if body != "" || err == nil || (expected != nil && !errors.Is(err, expected)) || (code != "" && (!errors.As(err, &refusal) || refusal.Code != code)) {
			t.Fatalf("%s: expected %s %v, got %v", format, code, expected, err)
		}
	}
	installConfigSnapshot(t, m, s)
	for format := range formats {
		check(testToken, format, templateName(format+" only"), "", mirror.ErrConfigUnavailable)
		check(testToken, format, templateName("Default"), "", mirror.ErrConfigUnavailable)
		check(testToken, format, templateName("absent"), "TEMPLATE_NOT_FOUND", nil)
	}
	s.Users[0].RevokedAt = &at
	installConfigSnapshot(t, m, s)
	for format := range formats {
		check(testToken, format, templateName(format+" only"), "FORBIDDEN", nil)
		check(testToken, format, templateName("Default"), "FORBIDDEN", nil)
		check(testToken, format, nil, "FORBIDDEN", nil)
		check(testToken, format, templateName("absent"), "TEMPLATE_NOT_FOUND", nil)
		check("unknown", format, templateName("absent"), "NOT_FOUND", nil)
	}
	check(testToken, "xrayjson", templateName("xrayjson-array only"), "TEMPLATE_NOT_FOUND", nil)
	check(testToken, "stash", templateName("padded"), "TEMPLATE_NOT_FOUND", nil)
	p.TemplateNames = nil
	installConfigSnapshot(t, m, s)
	check(testToken, "stash", templateName("custom"), "", mirror.ErrConfigUnavailable)
	check(testToken, "stash", templateName("Default"), "FORBIDDEN", nil)
	s.DirectSettings.Full.RequestPolicy = nil
	installConfigSnapshot(t, m, s)
	check(testToken, "stash", templateName("custom"), "", mirror.ErrConfigUnavailable)
	check(testToken, "stash", templateName("Default"), "FORBIDDEN", nil)
}
