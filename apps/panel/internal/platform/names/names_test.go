package names_test

import (
	"slices"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/names"
)

// The order the old backend gave on the copy (bets/c2-core.md, node 22.22, ICU 78.2,
// en-US): not byte order.
func TestTheOrderIsTheOldBackends(t *testing.T) {
	want := []string{"ads_x", "ads-x", "ads.x", "ads@cn", "ads1", "adsx", "ёлка", "реклама", "яблоко"}
	got := []string{"яблоко", "adsx", "реклама", "ads1", "ads@cn", "ads.x", "ёлка", "ads-x", "ads_x"}
	slices.SortFunc(got, names.Compare)
	if !slices.Equal(got, want) {
		t.Fatalf("%v", got)
	}
	if names.Compare("a", "A") >= 0 {
		t.Fatal("lower case first, as en-US puts it")
	}
}

func TestLowerIsToLowerCase(t *testing.T) {
	for in, want := range map[string]string{
		"İstanbul": "i̇stanbul",
		"ΑΣ":       "ας",
		"ΑΣ Β":     "ας β",
		"Реклама":  "реклама",
		"ADS-X":    "ads-x",
	} {
		if got := names.Lower(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
