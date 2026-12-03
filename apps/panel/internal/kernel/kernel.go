// Package kernel is the shared kernel, level 0 (docs/arch/spec/03-domain.md,
// section 3): what every context speaks the same way. It imports nothing of the
// panel and holds no rules of any one context.
package kernel

import (
	"regexp"
	"strings"
	"time"
)

// Clock gives the time. An aggregate does not read the time itself (codex, rule 17):
// the service hands it a Clock, a test hands it a fixed one.
type Clock interface {
	Now() time.Time
}

// SystemClock is the wall clock.
type SystemClock struct{}

// Now is the wall clock's time.
func (SystemClock) Now() time.Time { return time.Now() }

// FixedClock always says the same time.
type FixedClock time.Time

// Now is the fixed time.
func (c FixedClock) Now() time.Time { return time.Time(c) }

// ID is a row's uuid as Prisma hands it out: lower case, with dashes.
type ID string

var uuidShape = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ParseID takes a uuid in either case, the way the old backend's checks do.
func ParseID(s string) (ID, bool) {
	if !uuidShape.MatchString(s) {
		return "", false
	}
	return ID(strings.ToLower(s)), true
}

// Bytes is a count of bytes: traffic, limits, sizes. 0 means none, not "no limit",
// unless the field says so.
type Bytes int64

// Fact is something the panel either knows or does not (P5): "not known" is its own
// value and never reads as false or zero.
type Fact[T any] struct {
	value T
	known bool
}

// Known is a fact the panel has.
func Known[T any](v T) Fact[T] { return Fact[T]{value: v, known: true} }

// Unknown is a fact the panel does not have.
func Unknown[T any]() Fact[T] { return Fact[T]{} }

// Get gives the value and whether it is known.
func (f Fact[T]) Get() (T, bool) { return f.value, f.known }

// IsKnown says whether the panel has the fact.
func (f Fact[T]) IsKnown() bool { return f.known }
