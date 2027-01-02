// Package pgconv turns the column types sqlc generates for pgx into the plain values
// read models carry: a uuid as Prisma prints it, NULL as nil. Named store.go because
// only stores use it and it knows the driver's types (codex, rule 3).
package pgconv

import (
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// UUID prints a uuid lower case with dashes; NULL is "".
func UUID(v pgtype.UUID) string {
	if !v.Valid {
		return ""
	}
	return uuid.UUID(v.Bytes).String()
}

// UUIDPtr is UUID with NULL as nil.
func UUIDPtr(v pgtype.UUID) *string {
	if !v.Valid {
		return nil
	}
	s := UUID(v)
	return &s
}

// Time is a timestamp in UTC; NULL is nil.
func Time(v pgtype.Timestamptz) *time.Time {
	if !v.Valid {
		return nil
	}
	t := v.Time.UTC()
	return &t
}

// Int8 is a bigint; NULL is nil.
func Int8(v pgtype.Int8) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}

// Int4 is an integer; NULL is nil.
func Int4(v pgtype.Int4) *int32 {
	if !v.Valid {
		return nil
	}
	n := v.Int32
	return &n
}

// Text is a varchar; NULL is nil.
func Text(v pgtype.Text) *string {
	if !v.Valid {
		return nil
	}
	s := v.String
	return &s
}
