package contract

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The chain's rule-sets against the old backend's on the copy: GEO_TS is the list
// the old chainRuleSet wrote, set|kind|sha|tag|sha256:size or null per line (geo-push.ts:66,
// run over every verified set of the copy: each tag, two with @cn or !, one that is not
// there).
func TestRuleSetsAreTheOldBackends(t *testing.T) {
	dsn, list := os.Getenv("READS_DATABASE_URL"), os.Getenv("GEO_TS")
	if dsn == "" || list == "" {
		t.Skip("READS_DATABASE_URL and GEO_TS: a copy and the old backend's rule-sets on it")
	}
	raw, err := os.ReadFile(list)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	g := NewGeoSets(pool)
	n := 0
	for _, line := range strings.Split(strings.TrimSpace(strings.TrimPrefix(string(raw), "\uFEFF")), "\n") {
		f := strings.Split(strings.TrimSpace(line), "|")
		if len(f) != 5 {
			continue
		}
		rs, err := g.ruleSet(context.Background(), f[2], f[3], f[1])
		if err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		got := "null"
		if rs != nil {
			got = rs.sha256 + ":" + strconv.Itoa(rs.size)
		}
		if got != f[4] {
			t.Errorf("%s %s %q: got %s, want %s", f[0], f[1], f[3], got, f[4])
		}
		n++
	}
	t.Logf("rule-sets equal to the old backend's: %d", n)
}
