package subpage

import (
	"strings"
	"testing"
	"time"
)

func TestNoticeEscapesAccountAndSeparatesRevoked(t *testing.T) {
	expiry := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	v := View{BrandTitle: "Test & Co", Lang: "ru", SubURL: "https://sub.example/sub/example-token", SupportURL: "https://help.example/?x=1&y=2", User: User{Username: "<reader>", Status: "expired", ExpireAt: &expiry}, DeadTexts: &DeadTexts{Expired: &LocalizedText{RU: "  Новая <ссылка>  "}}}
	page := Stopped(v)
	for _, s := range []string{"Test &amp; Co", "&lt;reader&gt;", "10 декабря 2026", "Новая &lt;ссылка&gt;", "id=\"copy-inline\"", "x=1&amp;y=2"} {
		if !strings.Contains(page, s) {
			t.Fatalf("missing %q", s)
		}
	}
	v.User.Status = "revoked"
	page = Stopped(v)
	if !strings.Contains(page, "Эта ссылка больше не работает") || strings.Contains(page, v.SubURL) || strings.Contains(page, "<script>") {
		t.Fatal("revoked page offered a token, script or wrong message")
	}
	page = Missing(v)
	if !strings.Contains(page, "Такой ссылки нет") || strings.Contains(page, v.SubURL) || strings.Contains(page, "&lt;reader&gt;") {
		t.Fatal("missing page included a subscriber")
	}
}

func TestStoppedTrafficUnits(t *testing.T) {
	amount := int64(1234 << 30)
	v := View{Lang: "ru", User: User{Status: "limited", TrafficUsedBytes: amount / 2, TrafficLimitBytes: &amount}}
	_, formatted := noticeUsage(v, activeRegistry.Labels["ru"])
	if formatted != "617 из 1\u00a0234 ГиБ" {
		t.Fatal(formatted)
	}
	if formatBytes(1536) != "1.5 KiB" || formatBytes(100<<20) != "100 MiB" || formatBytes(-1) != "0 B" {
		t.Fatal("unexpected binary byte formatting")
	}
}
