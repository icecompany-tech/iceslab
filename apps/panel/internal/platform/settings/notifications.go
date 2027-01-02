package settings

import "strings"

// Notifications is shared by the producer and its independent worker.
// All four settings are optional. A role that only delivers alerts needs no API settings.
type Notifications struct {
	WebhookURLs   []string
	WebhookSecret string
	TelegramToken string
	TelegramChat  string
}

func NotificationsFromEnv(lookup func(string) (string, bool)) Notifications {
	var cfg Notifications
	raw, _ := lookup("WEBHOOK_URLS")
	for _, u := range strings.Split(raw, ",") {
		if u = strings.TrimSpace(u); u != "" {
			cfg.WebhookURLs = append(cfg.WebhookURLs, u)
		}
	}
	cfg.WebhookSecret, _ = lookup("WEBHOOK_SECRET")
	cfg.TelegramToken, _ = lookup("TELEGRAM_BOT_TOKEN")
	cfg.TelegramChat, _ = lookup("TELEGRAM_CHAT_ID")
	return cfg
}
