package users

import (
	"strings"
	"testing"
	"time"
)

func TestFormatNearLimitsDigest(t *testing.T) {
	if got := FormatNearLimitsDigest(nil, nil); got != "" {
		t.Fatal("empty digest should be omitted")
	}
	at := time.Date(2026, 12, 12, 23, 0, 0, 0, time.FixedZone("x", 3*60*60))
	got := FormatNearLimitsDigest([]NearExpiry{{Username: "a_b", ExpireAt: &at}}, []NearCap{{Username: "cap*", Percent: 91}})
	for _, want := range []string{"Expiring soon (<= 3d)", "a\\_b: 2026-12-12", "Near traffic cap (>= 90%)", "cap\\*: 91%"} {
		if !strings.Contains(got, want) {
			t.Fatalf("digest missing %q: %s", want, got)
		}
	}
}
