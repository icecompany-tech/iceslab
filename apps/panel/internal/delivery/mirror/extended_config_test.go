package mirror_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func extendedFixture() snapshot.Snapshot {
	s := fullConfigFixture()
	s.DirectHosts[0].Full.ExtendedFormats = true
	s.DirectSettings.Full.RequestPolicy = &snapshot.RequestPolicy{
		DefaultFormat: "plain", ExtendedFrames: true,
		TemplateNames: map[snapshot.TemplateKey]struct{}{}, Templates: map[string]map[string]snapshot.RequestTemplate{},
	}
	return s
}

func TestExistingTemplateIsLoadedAfterRevocationCheck(t *testing.T) {
	s := extendedFixture()
	name := "Anchored"
	p := s.DirectSettings.Full.RequestPolicy
	p.TemplateNames[snapshot.TemplateKey{Type: "stash", Name: name}] = struct{}{}
	p.Templates["stash"] = map[string]snapshot.RequestTemplate{name: {
		ID: "stash-anchors", Type: "stash", Name: name,
		Body: "proxies: []\nproxy-groups:\n  - &g {name: group, type: select, proxies: []}\nextra: *g\n",
	}}
	m := mirror.New(kernel.FixedClock(at))
	req := mirror.ClientRequest{Format: "stash", Template: &name}
	installConfigSnapshot(t, m, s)
	if body, err := m.RequestBody(testToken, req); body != "" || !errors.Is(err, mirror.ErrTemplateUnavailable) {
		t.Fatalf("active account with unsupported frame: %v", err)
	}
	s.Users[0].RevokedAt = &at
	installConfigSnapshot(t, m, s)
	var refusal *kernel.Refusal
	if body, err := m.RequestBody(testToken, req); body != "" || !errors.As(err, &refusal) || refusal.Code != "FORBIDDEN" || refusal.Fields["reason"] != "REVOKED" {
		t.Fatalf("revocation should precede frame parsing: %v", err)
	}
	req.Template = templateName("absent")
	if body, err := m.RequestBody(testToken, req); body != "" || !errors.As(err, &refusal) || refusal.Code != "TEMPLATE_NOT_FOUND" {
		t.Fatalf("missing explicit frame should precede revocation: %v", err)
	}
}

func TestFourSavedFormatsFollowSnapshotGrants(t *testing.T) {
	for format, typ := range map[string]string{"stash": "stash", "clash-legacy": "clash", "xrayjson": "xray-json", "xrayjson-array": "xray-json-array"} {
		t.Run(format, func(t *testing.T) {
			s := extendedFixture()
			h := &s.DirectHosts[0]
			h.Kind = "trojan"
			h.Link.SecurityLayer = "tls"
			h.Full.ServerDescription = "Sample description"
			h.Hidden = true
			p := s.DirectSettings.Full.RequestPolicy
			name := "Office"
			p.Rules = []snapshot.RequestRule{{ID: "match", Pattern: "^Sample/", Format: format, TemplateName: &name}}
			body := `{"marker":"OfficeOnly","iceslab":{"includeHiddenHosts":true},"outbounds":[]}`
			if format == "stash" || format == "clash-legacy" {
				body = "marker: OfficeOnly\niceslab: {includeHiddenHosts: true}\nproxies: []\n"
			}
			p.TemplateNames[snapshot.TemplateKey{Type: typ, Name: name}] = struct{}{}
			p.Templates[typ] = map[string]snapshot.RequestTemplate{name: {ID: "office", Type: typ, Name: name, Body: body}}
			m := mirror.New(kernel.FixedClock(at))
			req := mirror.ClientRequest{UserAgent: "Sample/1", Accept: "application/json"}
			read := func(req mirror.ClientRequest, wantHost bool) string {
				t.Helper()
				out, err := m.RequestBody(testToken, req)
				if err != nil || strings.Contains(out, "direct.example") != wantHost {
					t.Fatalf("wrong endpoint or refusal: %v", err)
				}
				return out
			}
			installConfigSnapshot(t, m, s)
			if !strings.Contains(read(req, true), "OfficeOnly") {
				t.Fatal("first SRR did not select its frame")
			}
			explicit := mirror.ClientRequest{Format: format, Template: &name, UserAgent: "Happ/1"}
			if out := read(explicit, true); strings.Contains(out, "Sample description") != (format != "xrayjson") {
				t.Fatal("wrong description for format")
			}
			read(mirror.ClientRequest{Format: format}, false)
			switch format {
			case "stash":
				h.Full.StashDisabled = true
			case "clash-legacy":
				h.Full.ClashLegacyDisabled = true
			case "xrayjson":
				h.Full.XrayJSONDisabled = true
			case "xrayjson-array":
				h.Full.XrayJSONArrayDisabled = true
			}
			installConfigSnapshot(t, m, s)
			read(req, false)
			*h.Full = snapshot.FullHostOptions{ExtendedFormats: true}
			s.Users[0].SquadIDs = []string{"two"}
			installConfigSnapshot(t, m, s)
			read(req, true)
			s.Users[0].SquadIDs = nil
			installConfigSnapshot(t, m, s)
			read(req, false)
			delete(p.TemplateNames, snapshot.TemplateKey{Type: typ, Name: name})
			delete(p.Templates[typ], name)
			installConfigSnapshot(t, m, s)
			if strings.Contains(read(req, false), "OfficeOnly") {
				t.Fatal("deleted SRR frame survived publication")
			}
			_, err := m.RequestBody(testToken, explicit)
			var refusal *kernel.Refusal
			if !errors.As(err, &refusal) || refusal.Code != "TEMPLATE_NOT_FOUND" {
				t.Fatalf("expected named template refusal: %v", err)
			}
		})
	}
}

func TestXrayFormatsWithHysteriaOnly(t *testing.T) {
	s := extendedFixture()
	h := &s.DirectHosts[0]
	h.Kind = "unsupported"
	h.Hysteria = &render.HysteriaOptions{}
	h.Full.HysteriaXrayUpMbps = "15"
	s.Users[0].Credentials.HysteriaPassword = "sample-password"
	m := mirror.New(kernel.FixedClock(at))
	installConfigSnapshot(t, m, s)
	read := func(format string) string {
		t.Helper()
		b, err := m.DirectBody(testToken, format)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	if strings.Contains(read("xrayjson"), "sample-password") {
		t.Fatal("single Xray included Hysteria")
	}
	array := read("xrayjson-array")
	if !strings.Contains(array, "sample-password") || !strings.Contains(array, "15mbps") {
		t.Fatal("array lost Hysteria credentials or bandwidth")
	}
	if strings.Contains(read("clash-legacy"), "sample-password") || !strings.Contains(read("stash"), "sample-password") {
		t.Fatal("Hysteria dialect gate")
	}
	s.Users[0].SquadIDs = nil
	installConfigSnapshot(t, m, s)
	if got := read("xrayjson-array"); got != "[]\n" {
		t.Fatal("empty array after grant revocation")
	}
}

func TestXrayFragmentOverrideInMirror(t *testing.T) {
	s := extendedFixture()
	s.DirectSettings.Full.TLSFragment = true
	m := mirror.New(kernel.FixedClock(at))
	installConfigSnapshot(t, m, s)
	on, off := true, false
	for _, format := range []string{"xrayjson", "xrayjson-array", "stash", "clash-legacy"} {
		for _, fragment := range []*bool{nil, &off, &on} {
			r := mirror.ClientRequest{Format: format, Fragment: fragment}
			body, err := m.RequestBody(testToken, r)
			want := strings.HasPrefix(format, "xrayjson") && (fragment == nil || *fragment)
			if err != nil || strings.Contains(body, "dialerProxy") != want {
				t.Fatalf("fragment for %s: %v", format, err)
			}
		}
	}
}
