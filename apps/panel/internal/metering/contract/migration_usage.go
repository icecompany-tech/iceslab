package contract

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

var ErrUsageConflict = errors.New("migration usage or subscriber changed")

type MigrationUsage struct {
	UsedBytes, LifetimeBytes int64
	LastResetAt              *time.Time
}

type UsageTransfer struct {
	UserID        uuid.UUID
	SourceID      string
	LimitBytes    *int64
	Strategy      string
	Before, After MigrationUsage
}

func (in UsageTransfer) valid(now time.Time) bool {
	// Keep the user's 128-code-point bound and match the stored ID verbatim.
	// Empty IDs do not identify a transfer, and PostgreSQL text excludes NUL.
	if in.UserID == uuid.Nil || in.SourceID == "" || utf8.RuneCountInString(in.SourceID) > 128 ||
		!utf8.ValidString(in.SourceID) || strings.ContainsRune(in.SourceID, 0) {
		return false
	}
	switch in.Strategy {
	case "no_reset", "day", "week", "month", "rolling":
	default:
		return false
	}

	before, after := in.Before, in.After
	if !before.valid(now) || !after.valid(now) || after.UsedBytes < before.UsedBytes ||
		after.LifetimeBytes < before.LifetimeBytes || (in.LimitBytes != nil && (*in.LimitBytes <= 0 || after.UsedBytes > *in.LimitBytes)) {
		return false
	}
	// A pristine account can adopt historical counters and the original
	// reset timestamp. Subsequent transfers account for usage in that window.
	if before == (MigrationUsage{}) {
		return true
	}
	return sameUsageReset(before.LastResetAt, after.LastResetAt) &&
		after.UsedBytes-before.UsedBytes == after.LifetimeBytes-before.LifetimeBytes
}

func (u MigrationUsage) valid(now time.Time) bool {
	return u.UsedBytes >= 0 && u.LifetimeBytes >= u.UsedBytes &&
		(u.LastResetAt == nil || (!u.LastResetAt.IsZero() && u.LastResetAt.UTC().Year() >= 1 && !u.LastResetAt.After(now) &&
			u.LastResetAt.Nanosecond()%int(time.Microsecond) == 0))
}

func (u MigrationUsage) equal(other MigrationUsage) bool {
	return u.UsedBytes == other.UsedBytes && u.LifetimeBytes == other.LifetimeBytes &&
		sameUsageReset(u.LastResetAt, other.LastResetAt)
}

func sameUsageReset(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}
