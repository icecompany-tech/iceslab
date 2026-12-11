package users

import (
	"fmt"
	"strings"
	"time"
)

const (
	NearExpiryDays = 3
	NearCapPercent = 90
)

type NearExpiry struct {
	Username string
	ExpireAt *time.Time
}
type NearCap struct {
	Username string
	Percent  int
}

// FormatNearLimitsDigest mirrors the Fastify once-daily operator digest.
func FormatNearLimitsDigest(expiring []NearExpiry, nearCap []NearCap) string {
	if len(expiring) == 0 && len(nearCap) == 0 {
		return ""
	}
	lines := []string{"*Iceslab daily digest*"}
	if len(expiring) > 0 {
		lines = append(lines, fmt.Sprintf("*Expiring soon (<= %dd):*", NearExpiryDays))
		for _, u := range expiring {
			date := "?"
			if u.ExpireAt != nil {
				date = u.ExpireAt.UTC().Format("2006-01-02")
			}
			lines = append(lines, "- "+escapeTelegramMarkdown(u.Username)+": "+date)
		}
	}
	if len(nearCap) > 0 {
		lines = append(lines, fmt.Sprintf("*Near traffic cap (>= %d%%):*", NearCapPercent))
		for _, u := range nearCap {
			lines = append(lines, fmt.Sprintf("- %s: %d%%", escapeTelegramMarkdown(u.Username), u.Percent))
		}
	}
	return strings.Join(lines, "\n")
}

func escapeTelegramMarkdown(s string) string {
	return strings.NewReplacer("_", "\\_", "*", "\\*", "[", "\\[", "`", "\\`").Replace(s)
}
