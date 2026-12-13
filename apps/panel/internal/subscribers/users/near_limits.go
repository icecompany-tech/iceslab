package users

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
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
	err := pgx.BeginTxFunc(ctx, w.db, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT username, expire_at
FROM users
WHERE deleted_at IS NULL AND status='active'
  AND expire_at >= $1 AND expire_at <= $2
ORDER BY expire_at ASC LIMIT 50`, at, at.AddDate(0, 0, NearExpiryDays))
		if err != nil {
			return fmt.Errorf("query expiring users: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var v NearExpiry
			if err := rows.Scan(&v.Username, &v.ExpireAt); err != nil {
				return fmt.Errorf("scan expiring user: %w", err)
			}
			expiring = append(expiring, v)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("iterate expiring users: %w", err)
		}
		rows, err = tx.Query(ctx, `SELECT u.username,
FLOOR((t.used_traffic_bytes::numeric * 100) / u.traffic_limit_bytes)::int
FROM users u JOIN user_traffic t ON t.user_id=u.id
WHERE u.deleted_at IS NULL AND u.status='active'
  AND u.traffic_limit_bytes > 0
  AND t.used_traffic_bytes >= FLOOR(u.traffic_limit_bytes * 0.9)
  AND t.used_traffic_bytes < u.traffic_limit_bytes
ORDER BY (t.used_traffic_bytes::numeric / u.traffic_limit_bytes) DESC, u.id
LIMIT 50`)
		if err != nil {
			return fmt.Errorf("query near-cap users: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var v NearCap
			if err := rows.Scan(&v.Username, &v.Percent); err != nil {
				return fmt.Errorf("scan near-cap user: %w", err)
			}
			nearCap = append(nearCap, v)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("iterate near-cap users: %w", err)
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
