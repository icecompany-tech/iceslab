package subpage

import (
	"strings"
	"testing"
	"time"
)

func activeTestView() View {
	return View{
		BrandTitle: "Example Panel", Lang: "en",
		SubURL: "https://sub.example/sub/fixture?lang=en&example=1",
		User:   User{Username: "Fixture", Status: "active"},
	}
}

func requirePageFragments(t *testing.T, page string, fragments ...string) {
	t.Helper()
	for _, s := range fragments {
		if !strings.Contains(page, s) {
			t.Errorf("missing %q", s)
		}
	}
}

func TestActiveEmptyStillProvidesSetupAndManualImport(t *testing.T) {
	v := activeTestView()
	v.Lang = "ru"
	v.CarriedFormats = []string{}
	v.ProtocolSwitch = &ProtocolSwitch{Available: []string{"xray", "hysteria"}, Selected: []string{"xray"}}
	page, err := Active(v)
	if err != nil {
		t.Fatal(err)
	}
	requirePageFragments(t, page, `<html lang="ru">`, `<body class="nojs active-sub">`,
		`data-platform="ios"`, `data-platform="router"`, "data-proto-empty",
		`href="?protocols=hysteria"`, `href="?protocols=xray&amp;lang=en"`,
		`value="https://sub.example/sub/fixture?lang=en&amp;example=1"`)
	for _, forbidden := range []string{`href="https://sub.example/sub/fixture?lang=en&amp;example=1&amp;format=clash`, `id="scan"`} {
		if strings.Contains(page, forbidden) {
			t.Errorf("empty subscription offered %q", forbidden)
		}
	}
}

func TestActiveLayoutKeepsColumnsIndependent(t *testing.T) {
	page, err := Active(activeTestView())
	if err != nil {
		t.Fatal(err)
	}
	for _, css := range []string{
		"grid-template-columns:372px minmax(0,1fr);grid-template-rows:auto;",
		".active-layout .active-column {display:flex;flex-direction:column;gap:20px;min-width:0}",
		".active-layout .active-column--left {grid-column:1;grid-row:1}",
		".active-layout .active-column--right {grid-column:2;grid-row:1}",
		".active-layout .active-column {display:contents}",
		".active-layout .sub-card {order:0}.active-layout .install {order:1}.active-layout .scan {order:2}.active-layout .active-tools {order:3}",
	} {
		if !strings.Contains(page, css) {
			t.Errorf("missing independent layout rule %q", css)
		}
	}
	left := strings.Index(page, `class="active-column active-column--left"`)
	right := strings.Index(page, `class="active-column active-column--right"`)
	tools := strings.Index(page, `class="active-tools"`)
	if left < 0 || right < 0 || tools < left || tools > right {
		t.Error("the tools stack is not grouped independently from the setup stack")
	}
}

func TestActiveTVSetup(t *testing.T) {
	for _, tc := range []struct{ lang, label string }{
		{"en", "SUBSCRIPTION URL"},
		{"ru", "ССЫЛКА НА ПОДПИСКУ"},
	} {
		v := activeTestView()
		v.Lang = tc.lang
		v.Protocols = []string{"xray"}
		page, err := Active(v)
		if err != nil {
			t.Fatal(err)
		}
		for _, platform := range []string{"androidtv", "appletv"} {
			_, rest, found := strings.Cut(page, `data-platform="`+platform+`"`)
			panel, _, closed := strings.Cut(rest, "</section>")
			if !found || !closed || strings.Count(panel, `class="step__title"`) != 4 {
				t.Fatalf("%s/%s: expected four TV steps", tc.lang, platform)
			}
			requirePageFragments(t, panel, `class="step__field-label">`+tc.label+`</div>`,
				`class="step__field-value">https://sub.example/sub/fixture?lang=en&amp;example=1</div>`)
			if strings.Contains(strings.ToLower(panel), "apk") {
				t.Errorf("%s/%s: unexpected APK instructions", tc.lang, platform)
			}
		}
	}
}

func TestActiveShowsOnlyCarriedFormatsAndPerNodeHandouts(t *testing.T) {
	v := activeTestView()
	v.Protocols = []string{"xray", "amneziawg", "mtproto"}
	v.CarriedFormats = []string{"clash"}
	v.AWGNodes = []AWGNode{
		{NodeName: "Demo NL", ID: "demo/NL", Conf: "[Interface]\n# NL", VPNKey: "vpn://bmw"},
		{NodeName: "Demo SE", ID: "demo/SE", Conf: "[Interface]\n# SE"},
	}
	v.MTProtoNodes = []MTProtoNode{{NodeName: "Demo MT", TmeURI: "https://t.me/proxy?server=example.invalid"}}
	v.OutlineNodes = []OutlineNode{{NodeName: "Demo Outline", Key: "ssconf://sub.example/sub/fixture?format=outline"}}
	page, err := Active(v)
	if err != nil {
		t.Fatal(err)
	}
	requirePageFragments(t, page, `data-pick="ios"`, `data-app="Happ"`, `data-node-picker`,
		".nojs #downloads .all-apps__body{display:flex}",
		`data-target="awg:Demo SE" data-app="conf"`,
		`data-qr-text="B8ABAAAAAAJubA" data-qr-ecc="low"`,
		`&amp;format=wgconf&amp;node=demo%2FNL&amp;dl=1"`,
		`&amp;format=clash&amp;dl=1"`, `href="https://t.me/proxy?server=example.invalid"`,
		`href="ssconf://sub.example/sub/fixture?format=outline"`)
	if strings.Contains(page, "&amp;format=singbox") {
		t.Error("unexpected download outside the carried formats")
	}
	apps := []string{}
	v.AppIDs = &apps
	page, err = Active(v)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{`id="downloads"`, `id="scan"`, `data-app="Happ"`} {
		if strings.Contains(page, forbidden) {
			t.Errorf("empty app allowlist offered %q", forbidden)
		}
	}
}

func TestMTProtoUsesNativeOpenAndWebCopy(t *testing.T) {
	v := activeTestView()
	v.Protocols = []string{"mtproto"}
	v.MTProtoNodes = []MTProtoNode{{
		NodeName: "Demo MT",
		URI:      "tg://proxy?server=mt.example.com&port=443&secret=ee00",
		TmeURI:   "https://t.me/proxy?server=mt.example.com&port=443&secret=ee00",
	}}
	page, err := Active(v)
	if err != nil {
		t.Fatal(err)
	}
	requirePageFragments(t, page,
		`href="tg://proxy?server=mt.example.com&amp;port=443`,
		`data-copy-text="https://t.me/proxy?server=mt.example.com&amp;port=443`)
}

func TestMTProtoWebFallbackRejectsUnsafeScheme(t *testing.T) {
	v := activeTestView()
	v.Protocols = []string{"mtproto"}
	v.MTProtoNodes = []MTProtoNode{
		{NodeName: "Web only", TmeURI: "https://t.me/proxy?server=web.example.com&port=443&secret=ee00"},
		{NodeName: "Unsafe", URI: "javascript:alert(1)", TmeURI: "javascript:alert(2)"},
	}
	page, err := Active(v)
	if err != nil {
		t.Fatal(err)
	}
	requirePageFragments(t, page, `href="https://t.me/proxy?server=web.example.com&amp;port=443`)
	if strings.Contains(page, "javascript:") || strings.Contains(page, "Unsafe") {
		t.Fatal("unsafe MTProto row was rendered")
	}
}

func TestTelegramHTTPFieldsAreCopiedSeparatelyWithoutDeepLink(t *testing.T) {
	t.Parallel()
	v := activeTestView()
	v.TelegramProxies = []TelegramProxy{{
		NodeName: "node", Kind: "http", Host: "proxy.example", Port: 3128, Username: "alice", Password: "secret",
	}}
	page, err := Active(v)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"proxy.example", "3128", "alice", "secret"} {
		if !strings.Contains(page, `data-copy-text="`+value+`"`) {
			t.Fatalf("missing copy field %q", value)
		}
	}
	if strings.Contains(page, `href="tg://`) {
		t.Fatal("HTTP proxy must not render a Telegram deep link")
	}
	if count := strings.Count(page, `class="dl-row__field"`); count != 4 {
		t.Fatalf("field count = %d, want 4", count)
	}
}

func TestActiveExpiryAndMarkupSafety(t *testing.T) {
	v := activeTestView()
	v.BrandTitle = `Example <b>&</b>`
	v.User.Username = `<img src=x onerror="alert(1)">`
	v.SubURL += `&marker=</script><script>alert(1)</script>`
	v.SupportURL = "javascript:alert(1)"
	v.Now = time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	expires := v.Now.Add(6 * 24 * time.Hour)
	limit := int64(100 << 20)
	v.User.ExpireAt, v.User.TrafficLimitBytes = &expires, &limit
	v.User.TrafficUsedBytes = 99 << 20
	page, err := Active(v)
	if err != nil {
		t.Fatal(err)
	}
	requirePageFragments(t, page, "&lt;img src=x", "Example &lt;b&gt;&amp;&lt;/b&gt;", "December 10, 2026",
		`sub-card__note--warn`, `\u003c/script>`)
	for _, forbidden := range []string{`<img src=x`, `<script>alert(1)</script>`, `href="javascript:`, `class="low"`} {
		if strings.Contains(page, forbidden) {
			t.Errorf("unexpected raw markup or quota warning %q", forbidden)
		}
	}
}
