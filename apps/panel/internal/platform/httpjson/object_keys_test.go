package httpjson_test

import (
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"slices"
	"testing"
)

func TestObjectKeyOrderIncludesIndicesAndFirstAssignment(t *testing.T) {
	raw := []byte(`{"q":1,"10":{},"2":null,"01":"x","q":9,"4294967295":true,"4294967294":[],"a":0}`)
	if got := httpjson.ObjectKeys(raw); !slices.Equal(got, []string{"2", "10", "4294967294", "q", "01", "4294967295", "a"}) {
		t.Fatalf("keys %q", got)
	}
}
