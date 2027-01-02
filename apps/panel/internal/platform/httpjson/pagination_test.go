package httpjson_test

import (
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

// The bound PostgreSQL parameters, recorded from both models' findMany
// using the pinned Prisma client with a recording driver adapter.
func TestPrismaPageOffset(t *testing.T) {
	const maxSafe = 1<<53 - 1
	for _, tc := range []struct {
		page  int64
		limit int
		want  int64
	}{
		{1, 50, 0}, {2, 50, 50},
		{1<<31 + 1, 1, 2147483648}, {1 << 32, 1, 4294967295},
		{1<<32 + 1, 1, 0}, {1<<32 + 2, 1, 1},
		{18014398509483, 500, 8},
		{maxSafe, 1, 4294967294}, {maxSafe, 100, 4294967096}, {maxSafe, 500, 4294966296},
	} {
		if got := httpjson.PrismaPageOffset(tc.page, tc.limit); got != tc.want {
			t.Errorf("page %d limit %d: offset %d, want %d", tc.page, tc.limit, got, tc.want)
		}
	}
}
