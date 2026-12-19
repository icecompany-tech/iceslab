package httpjson

import "strconv"

// PrismaPageOffset reproduces the PostgreSQL OFFSET bound by the Prisma 7.10
// query compiler for the users and nodes rosters. Both routes validate page
// as a positive JS safe integer and cap limit at 500 and 100 respectively.
func PrismaPageOffset(page int64, limit int) int64 {
	product := (page - 1) * int64(limit)
	if product > 1<<53-1 {
		// The JS skip crosses the JSON boundary as a shortest decimal number.
		// This can differ from the exact integer represented by its float64.
		decimal := strconv.FormatFloat(float64(product), 'f', -1, 64)
		product, _ = strconv.ParseInt(decimal, 10, 64) // validated product is below 2^63
	}
	return int64(uint32(product))
}
