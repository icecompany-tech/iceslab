package httpjson_test

import (
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

func TestZodLengthsCountCodePoints(t *testing.T) {
	for _, c := range []struct {
		value string
		ok    bool
	}{
		{"😀😀", true}, {"e\u0301", true}, {"😀", false}, {"😀😀😀", false},
	} {
		var check httpjson.Check
		if got := check.Length("name", c.value, 2, 2); got != c.ok {
			t.Fatalf("length bound for %q: %v", c.value, got)
		}
	}
}
