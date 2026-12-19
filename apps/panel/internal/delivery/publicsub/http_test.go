package publicsub

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func TestPublicQuery(t *testing.T) {
	r := httptest.NewRequest("GET", "/s/fixture-token/clash?format=bad&topN=0x10&protocols=%20XRAY,Hysteria,xray&template=%EF%BB%BFMain+&bundle=url-test&routing=ru-split&fragment=0&dl=1&node=Gateway&lang=en", nil)
	r.Header.Set("Accept", "text/html,application/json")
	r.Header.Set("User-Agent", "fixture-client")
	r.Header.Set("CF-IPCountry", "DE")
	r.Header.Set("X-Country-Code", "US")
	r.Header.Set("X-Hwid", "fictional-device")
	q, e := Parse(r, new("clash"))
	if e != nil || q.Format != "clash" || q.TopN != 16 || q.HTML || !q.Download || q.Template == nil || *q.Template != "Main" || q.Node == nil || *q.Node != "Gateway" || q.Routing != "ru-split" || q.Bundle != "url-test" || q.Fragment == nil || *q.Fragment || q.Lang != "en" || q.UserAgent != "fixture-client" || q.HWID != "fictional-device" || q.Country != "DE" || !slices.Equal(q.Protocols, []string{"hysteria", "xray"}) {
		t.Fatal("lost or misparsed public subscription parameters", e)
	}
	r.URL.RawQuery = "ignored=1&protocols=,+,%20&topN=0b11"
	r.Header.Del("CF-IPCountry")
	r.Header.Set("X-Hwid", strings.Repeat("🔑", 128))
	q, e = Parse(r, nil)
	if e != nil || q.TopN != 3 || !q.HTML || len(q.Protocols) != 0 || q.HWID != "" || q.Country != "US" {
		t.Fatal("default and narrowing semantics", e)
	}
	q, e = Parse(r, new("base64"))
	if e != nil || q.Format != "plain" || q.HTML {
		t.Fatal("client path base64 must choose plain")
	}
	for _, token := range []string{strings.Repeat("🔑", 8), strings.Repeat("x", 128)} {
		if ValidateToken(token) != nil {
			t.Fatal("valid code point token bound")
		}
	}
	for _, token := range []string{"secret", strings.Repeat("🔑", 7), strings.Repeat("x", 129)} {
		e := ValidateToken(token)
		if e == nil || e.Status != 400 || strings.Contains(fmt.Sprint(e.Body), token) || strings.Contains(e.Error(), token) {
			t.Fatal("rejected token leaked or was accepted")
		}
	}
}

func TestPublicQueryErrorOrder(t *testing.T) {
	cases := []struct {
		client      *string
		query, code string
		status      int
		fields      []string
	}{
		{new("no-such"), "format=bad&protocols=other", "UNKNOWN_CLIENT", 404, nil},
		{nil, "format=bad&protocols=other", "UNKNOWN_FORMAT", 400, nil},
		{nil, "format=raw&format=json&topN=-1&protocols=,Xx,Qq", "SUBSCRIPTION_PROTOCOL_UNKNOWN", 400, nil},
		{nil, "format=raw&format=json&bundle=&topN=1&topN=2&routing=x&template=%20&fragment=3&node=&lang=de&dl=x&protocols=xray&protocols=xray", "VALIDATION_ERROR", 400, strings.Fields("format bundle topN routing template fragment node lang dl protocols")},
		{nil, "topN=0", "VALIDATION_ERROR", 400, []string{"topN"}},
		{nil, "topN=2.5", "VALIDATION_ERROR", 400, []string{"topN"}},
		{nil, "topN=33", "VALIDATION_ERROR", 400, []string{"topN"}},
		{nil, "template=x&template=x&node=x&node=x", "VALIDATION_ERROR", 400, []string{"template", "node"}},
		{nil, "format=", "UNKNOWN_FORMAT", 400, nil},
		{nil, "node=" + strings.Repeat("a", 65), "VALIDATION_ERROR", 400, []string{"node"}},
		{nil, "protocols=" + strings.Repeat("xray,", 52), "VALIDATION_ERROR", 400, []string{"protocols"}},
	}
	for _, tc := range cases {
		r := httptest.NewRequest("GET", "/s/synthetic-private?"+tc.query, nil)
		_, e := Parse(r, tc.client)
		if e == nil || e.Status != tc.status || e.Body["error"] != tc.code {
			t.Errorf("%q: want %s, got %#v", tc.query, tc.code, e)
			continue
		}
		if tc.fields != nil {
			var got []string
			for _, i := range e.Body["issues"].([]any) {
				got = append(got, i.(map[string]any)["path"].([]string)[0])
			}
			if !slices.Equal(got, tc.fields) {
				t.Errorf("schema issue fields %v, want %v", got, tc.fields)
			}
		}
		w := httptest.NewRecorder()
		w.Header().Set("Content-Disposition", "attachment")
		w.Header().Set("X-Hwid-Active", "1/3")
		e.Write(w)
		if w.Code != tc.status || w.Header().Get("Content-Disposition") != "" || w.Header().Get("X-Hwid-Active") != "1/3" || strings.Contains(w.Body.String(), "synthetic-private") {
			t.Fatal("unsafe or incomplete error response")
		}
	}
	r := httptest.NewRequest("GET", "/s/example?format=raw&format=wrong", nil)
	q, e := Parse(r, new("mihomo"))
	if e != nil || q.Format != "mihomo" {
		t.Fatal("path must replace the whole repeated format")
	}
}

func TestMetadataAndSupportURL(t *testing.T) {
	now := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	exp := now.Add(24*time.Hour + time.Millisecond)
	m := Metadata{BrandName: "Fallback", ProfileTitle: new("Панель"), SupportURL: "https://поддержка.рф/путь?q=привет", UpdateIntervalHours: 12, AnnounceTemplate: "{{TRAFFIC_LEFT}} {{DAYS_LEFT}} {{SUPPORT_URL}}"}
	const support = "https://xn--80ahaefyxhn.xn--p1ai/%D0%BF%D1%83%D1%82%D1%8C?q=%D0%BF%D1%80%D0%B8%D0%B2%D0%B5%D1%82"
	h := http.Header{}
	SetMetadata(h, m, Usage{TrafficLimitBytes: new(int64(2048)), TrafficUsedBytes: 512, ExpireAt: &exp}, now)
	title, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(h.Get("Profile-Title"), "base64:"))
	if err != nil || string(title) != "Панель" {
		t.Fatal("title encoding", err)
	}
	b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(h.Get("Announce"), "base64:"))
	if err != nil || string(b) != "1.5 KiB 2 "+support || h.Get("Support-URL") != support || h.Get("Profile-Update-Interval") != "12" || h.Get("Subscription-Userinfo") != fmt.Sprintf("upload=0; download=512; total=2048; expire=%d", exp.Unix()) {
		t.Fatal("inconsistent subscription metadata", h)
	}
	h = http.Header{}
	SetMetadata(h, Metadata{BrandName: "A", AnnounceTemplate: "{{TRAFFIC_LEFT}}/{{DAYS_LEFT}}"}, Usage{TrafficUsedBytes: -5}, now)
	if h.Get("Profile-Title") != base64Header("A") || h.Get("Announce") != base64Header("∞/∞") || h.Get("Subscription-Userinfo") != "upload=0; download=0; total=0; expire=0" {
		t.Fatal("unlimited metadata", h)
	}
	h = http.Header{}
	SetMetadata(h, Metadata{}, Usage{TrafficUsedBytes: 9007199254740993}, now)
	if h.Get("Subscription-Userinfo") != "upload=0; download=9007199254740992; total=0; expire=0" {
		t.Fatal("legacy numeric precision")
	}
	for src, want := range map[string]string{
		"": "", "file:///tmp/f": "", "javascript:alert(1)": "", "not a url": "", "http://host:70000/": "",
		"HTTPS://EXAMPLE.COM:443/x/../z": "https://example.com/z", "https://example.com": "https://example.com/", "tg://resolve?domain=demo": "tg://resolve?domain=demo",
	} {
		if got := NormalizeSupportURL(src); got != want {
			t.Errorf("URL %q -> %q, want %q", src, got, want)
		}
	}
}

func TestPublicFileHeaders(t *testing.T) {
	for _, tc := range []struct {
		fmt, kind, file string
		dl              bool
	}{
		{"json", "application/json", "", false}, {"singbox", "application/json", "A__-EU-singbox.json", true},
		{"plain", "text/plain", "", true}, {"raw", "text/plain", "A__-EU-raw.txt", true},
		{"clash", "text/yaml", "A__-EU-clash.yaml", true}, {"clash-legacy", "text/yaml", "A__-EU-clash-legacy.txt", true},
		{"mihomo", "text/yaml", "A__-EU-mihomo.txt", true}, {"stash", "text/yaml", "A__-EU-stash.txt", true},
		{"wgconf", "text/plain", "A__-EU.conf", false}, {"wgconf", "text/plain", "A__-EU.conf", true},
		{"xkeen", "application/json", "A__-xkeen.json", false}, {"outline", "application/json", "A__-EU-outline.json", true},
		{"amneziavpn", "text/plain", "A__-EU-amneziavpn.txt", true}, {"surge", "text/plain", "A__-EU-surge.conf", true},
		{"quantumultx", "text/plain", "A__-EU-quantumultx.conf", true}, {"loon", "text/plain", "A__-EU-loon.conf", true},
		{"xrayjson", "application/json", "A__-EU-xrayjson.json", true}, {"xrayjson-array", "application/json", "A__-EU-xrayjson-array.json", true},
	} {
		h := http.Header{}
		SetFileHeaders(h, tc.fmt, "A😀", "EU", tc.dl)
		disposition := ""
		if tc.file != "" {
			disposition = `attachment; filename="` + tc.file + `"`
		}
		if h.Get("Content-Type") != tc.kind+"; charset=utf-8" || h.Get("Content-Disposition") != disposition {
			t.Errorf("%s: %v", tc.fmt, h)
		}
	}
	h := http.Header{}
	SetHTMLHeaders(h)
	SetHWID(h, 2, nil)
	if h.Get("X-Hwid-Active") != "2/unlimited" || h.Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("page headers", h)
	}
	SetHWID(h, 3, new(3))
	if h.Get("X-Hwid-Active") != "3/3" || HWIDDenied(3, 3).Body["limit"] != 3 {
		t.Fatal("HWID refusal")
	}
}

func TestPublicNarrowingAndTemplates(t *testing.T) {
	asked := []string{"amneziawg"}
	available := []string{"hysteria", "amneziawg"}
	msg, e := EmptyNarrowing("surge", asked, available)
	if e != nil || msg != "# the surge format does not carry amneziawg; its key is on the subscription page\n" {
		t.Fatal(msg, e)
	}
	msg, e = EmptyNarrowing("raw", []string{"xray", "amneziawg"}, available)
	if msg != "" || e == nil || e.Status != 404 || e.Body["message"] != "this subscription has no hosts of xray (it has hysteria, amneziawg); the raw format does not carry amneziawg; its key is on the subscription page" {
		t.Fatal(msg, e)
	}
	for f, typ := range map[string]string{"clash": "mihomo", "clash-legacy": "clash", "mihomo": "mihomo", "stash": "stash", "singbox": "singbox", "xrayjson": "xray-json", "xrayjson-array": "xray-json-array"} {
		e := FormatRefusal(kernel.Refuse("TEMPLATE_NOT_FOUND", "internal"), f, new("Missing"))
		if e.Status != 404 || e.Body["message"] != "no "+typ+` template named "Missing"` {
			t.Error(f, e.Body)
		}
	}
}

func TestPublicPageLanguage(t *testing.T) {
	for _, c := range []struct{ query, page, panel, header, want string }{
		{"ru", "en", "en", "en", "ru"}, {"", "en", "en", "ru-RU;q=0.9, en;q=0.1", "ru"}, {"", "", "en", "ru", "en"}, {"", "", "", "en;q=0, ru;q=.9", "en"}, {"", "", "", "ru-XX;q=0.9,en;q=0.9", "ru"}, {"", "ru", "en", "not-en", "ru"},
	} {
		if got := (Query{Lang: c.query, AcceptLanguage: c.header}).PageLanguage(c.page, c.panel); got != c.want {
			t.Errorf("%+v => %s", c, got)
		}
	}
}
