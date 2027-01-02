package settings_test

import (
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"slices"
	"testing"
)

func TestNotificationsDoNotNeedAPIEnvironment(t *testing.T) {
	values := map[string]string{"WEBHOOK_URLS": " http://fixture.invalid/a , ,http://fixture.invalid/b, http://fixture.invalid/a ", "WEBHOOK_SECRET": " fixture ", "TELEGRAM_CHAT_ID": "42", "TELEGRAM_BOT_TOKEN": "bot"}
	lookup := func(key string) (string, bool) { v, ok := values[key]; return v, ok }
	cfg := settings.NotificationsFromEnv(lookup)
	if !slices.Equal(cfg.WebhookURLs, []string{"http://fixture.invalid/a", "http://fixture.invalid/b", "http://fixture.invalid/a"}) || cfg.WebhookSecret != " fixture " || cfg.TelegramChat != "42" || cfg.TelegramToken != "bot" {
		t.Error("unexpected env handling")
	}
	clear(values)
	cfg = settings.NotificationsFromEnv(lookup)
	if len(cfg.WebhookURLs) != 0 || cfg.WebhookSecret != "" || cfg.TelegramChat != "" || cfg.TelegramToken != "" {
		t.Error("empty settings should disable notifications")
	}
}
