package mirror_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func templateName(s string) *string { return &s }

func TestRequestRuleFrameAndRevocation(t *testing.T) {
	const home = `{"marker":"saved-default","outbounds":[{"type":"selector","tag":"Auto","outbounds":[]},{"type":"direct","tag":"direct"}]}`
	const private = `{"marker":"work","iceslab":{"includeHiddenHosts":true},"outbounds":[{"type":"selector","tag":"Auto","outbounds":[]},{"type":"direct","tag":"direct"}]}`
	s := fullConfigFixture()
	s.DirectHosts[0].Hidden = true
	f := s.DirectSettings.Full
	f.SingboxDefaultOverride = true
	p := &snapshot.RequestPolicy{
		DefaultFormat: "plain",
		Rules:         []snapshot.RequestRule{{ID: "r1", Pattern: "(?i)^sample/", Format: "singbox", TemplateName: templateName("Work")}, {ID: "r2", Pattern: ".*", Format: "raw"}},
		Templates: map[string]map[string]snapshot.RequestTemplate{"singbox": {
			"Work":    {ID: "custom", Type: "singbox", Name: "Work", Body: private},
			"Default": {ID: "def", Type: "singbox", Name: "Default", Body: home},
		}},
	}
	f.RequestPolicy = p
	m := mirror.New(kernel.FixedClock(at))
	installConfigSnapshot(t, m, s)
	check := func(req mirror.ClientRequest, marker string, host bool) {
		t.Helper()
		data, err := m.RequestBody(testToken, req)
		if err != nil || !strings.Contains(data, marker) || strings.Contains(data, "direct.example") != host {
			t.Fatalf("unexpected template or host eligibility: %v", err)
		}
	}
	req := mirror.ClientRequest{UserAgent: "sAmPle/client", Accept: "application/json"}
	check(req, "work", true)
	// Explicit client path and query both suppress the winning rule's template.
	explicit := req
	explicit.Format = "singbox"
	check(explicit, "saved-default", false)
	explicit.Format, explicit.Client = "typo", "singbox"
	check(explicit, "saved-default", false)
	explicit.Template = templateName(" Work ")
	check(explicit, "work", true)
	// Template opt-in includes hidden hosts, respects the format switch and
	// cannot restore a revoked squad grant.
	s.DirectHosts[0].Full.SingboxDisabled = true
	installConfigSnapshot(t, m, s)
	check(req, "work", false)
	s.DirectHosts[0].Full.SingboxDisabled = false
	s.Users[0].SquadIDs = nil
	installConfigSnapshot(t, m, s)
	check(req, "work", false)
	delete(p.Templates["singbox"], "Work")
	installConfigSnapshot(t, m, s)
	check(req, "saved-default", false)
	req.Template = templateName("Work")
	var refusal *kernel.Refusal
	data, err := m.RequestBody(testToken, req)
	if data != "" || !errors.As(err, &refusal) || refusal.Code != "TEMPLATE_NOT_FOUND" {
		t.Fatal("explicit missing template did not refuse")
	}
}

func TestRequestNegotiationPriorityAndRefusals(t *testing.T) {
	s := fullConfigFixture()
	s.DirectSettings.Full.RequestPolicy = &snapshot.RequestPolicy{DefaultFormat: "singbox", Rules: []snapshot.RequestRule{
		{ID: "one", Pattern: "^bad-format$", Format: "removed"},
		{ID: "two", Pattern: ".*", Format: "raw"},
	}}
	m := mirror.New(kernel.FixedClock(at))
	installConfigSnapshot(t, m, s)
	for _, tc := range []struct {
		r                 mirror.ClientRequest
		fragment, errPart string
	}{
		{mirror.ClientRequest{UserAgent: "bad-format", Accept: "APPLICATION/JSON;q=0"}, "", "json"},
		{mirror.ClientRequest{UserAgent: "bad-format"}, "tun-in", ""},
		{mirror.ClientRequest{UserAgent: "anything", Accept: "application/json"}, "vless://", ""},
		{mirror.ClientRequest{}, "tun-in", ""},
		{mirror.ClientRequest{UserAgent: "anything", Accept: "text/html"}, "", "html"},
		{mirror.ClientRequest{Format: "raw", Accept: "text/html"}, "vless://", ""},
		{mirror.ClientRequest{Format: "typo"}, "", "UNKNOWN_FORMAT"},
		{mirror.ClientRequest{Format: "raw", Client: "not-a-client"}, "", "UNKNOWN_CLIENT"},
		{mirror.ClientRequest{Format: "plain", Template: templateName("x")}, "", "TEMPLATE_NOT_FOR_FORMAT"},
		{mirror.ClientRequest{Format: "stash"}, "", mirror.ErrConfigUnavailable.Error()},
	} {
		data, err := m.RequestBody(testToken, tc.r)
		if tc.errPart != "" {
			if data != "" || err == nil || !strings.Contains(err.Error(), tc.errPart) {
				t.Fatalf("expected %s; got %v", tc.errPart, err)
			}
		} else if err != nil || !strings.Contains(data, tc.fragment) {
			t.Fatalf("unexpected negotiated file: %v", err)
		}
	}
	s.Users[0].Status = "disabled"
	installConfigSnapshot(t, m, s)
	req := mirror.ClientRequest{Format: "singbox", Template: templateName("missing")}
	for token, code := range map[string]string{testToken: "TEMPLATE_NOT_FOUND", "unknown": "NOT_FOUND"} {
		data, err := m.RequestBody(token, req)
		var refusal *kernel.Refusal
		if data != "" || !errors.As(err, &refusal) || refusal.Code != code {
			t.Fatalf("wanted %s, got %v", code, err)
		}
	}
}

func TestMihomoTemplateWithIndependentRouting(t *testing.T) {
	s := fullConfigFixture()
	f := s.DirectSettings.Full
	f.MihomoUnavailable = true
	f.RequestPolicy = &snapshot.RequestPolicy{DefaultFormat: "plain", Templates: map[string]map[string]snapshot.RequestTemplate{"mihomo": {}}}
	m := mirror.New(kernel.FixedClock(at))
	for _, tc := range []struct {
		doc     string
		allowed bool
	}{
		{"proxies: []\nrules: [MATCH,DIRECT]", true},
		{"iceslab: {routing: preset}\nproxies: []", true},
		{"iceslab: {routing: preset}\nproxies: []\nrules: []", false},
	} {
		f.RequestPolicy.Templates["mihomo"]["Own"] = snapshot.RequestTemplate{ID: "own", Type: "mihomo", Name: "Own", Body: tc.doc}
		installConfigSnapshot(t, m, s)
		body, err := m.RequestBody(testToken, mirror.ClientRequest{Format: "clash", Template: templateName("Own")})
		if tc.allowed {
			if err != nil || !strings.Contains(body, "direct.example") {
				t.Fatalf("independent frame refused: %v", err)
			}
		} else if !errors.Is(err, mirror.ErrConfigUnavailable) || body != "" {
			t.Fatal("incomplete preset rendered")
		}
	}
}

func TestRequestClientDescriptionAndHistoricFrames(t *testing.T) {
	s := fullConfigFixture()
	s.DirectHosts[0].Full.ServerDescription = "Example"
	f := s.DirectSettings.Full
	f.RequestPolicy = &snapshot.RequestPolicy{DefaultFormat: "plain"}
	m := mirror.New(kernel.FixedClock(at))
	installConfigSnapshot(t, m, s)
	for _, tc := range []struct {
		format, ua, want string
		shown            bool
	}{
		{"raw", "Happ/1", "?serverDescription=RXhhbXBsZQ==", true},
		{"raw", "happ/1", "?serverDescription", false},
		{"mihomo", "FlClash X/1", "serverDescription: Example", true},
		{"clash", "Other/1", "serverDescription", false},
	} {
		body, err := m.RequestBody(testToken, mirror.ClientRequest{Format: tc.format, UserAgent: tc.ua})
		if err != nil || strings.Contains(body, tc.want) != tc.shown {
			t.Fatalf("%s/%s: %v", tc.format, tc.ua, err)
		}
	}
	f.RequestPolicy = nil
	installConfigSnapshot(t, m, s)
	if _, err := m.RequestBody(testToken, mirror.ClientRequest{}); !errors.Is(err, mirror.ErrConfigUnavailable) {
		t.Fatal("old producer guessed priority")
	}
	for _, tc := range []struct {
		ua   string
		want error
	}{{"", mirror.ErrDirectUnsupported}, {"other/1", mirror.ErrConfigUnavailable}} {
		body, err := m.RequestBody(testToken, mirror.ClientRequest{UserAgent: tc.ua, Accept: "application/json"})
		if body != "" || !errors.Is(err, tc.want) || (tc.ua == "" && !strings.Contains(err.Error(), "json")) {
			t.Fatalf("old producer, Accept/UA precedence: %v", err)
		}
	}
	if _, err := m.DirectBody(testToken, "raw"); err != nil {
		t.Fatal(err)
	}
}
