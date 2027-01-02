package users

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users/sqlcgen"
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

// ListNearLimits reads the same bounded active-user windows as Fastify's
// daily digest. It runs both selections in one read-only transaction so the
// digest describes one snapshot of the operator roster.
func (w *UserWriter) ListNearLimits(ctx context.Context, at time.Time) ([]NearExpiry, []NearCap, error) {
	var expiring []NearExpiry
	var nearCap []NearCap
	err := w.withReadOnlyTx(ctx, func(q *sqlcgen.Queries) error {
		rows, err := q.NearExpiringUsers(ctx, sqlcgen.NearExpiringUsersParams{FromAt: at, ToAt: at.AddDate(0, 0, NearExpiryDays)})
		if err != nil {
			return fmt.Errorf("query expiring users: %w", err)
		}
		for _, row := range rows {
			expiring = append(expiring, NearExpiry{Username: row.Username, ExpireAt: row.ExpireAt})
		}
		capRows, err := q.NearCapUsers(ctx)
		if err != nil {
			return fmt.Errorf("query near-cap users: %w", err)
		}
		for _, row := range capRows {
			nearCap = append(nearCap, NearCap{Username: row.Username, Percent: int(row.Percent)})
		}
		return nil
	})
	if err != nil {
		return expiring, nearCap, fmt.Errorf("list near limits: %w", err)
	}
	return expiring, nearCap, nil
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
