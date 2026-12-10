package bindings

import (
	"slices"
	"testing"

	"github.com/google/uuid"
)

func TestHostOrderInput(t *testing.T) {
	id := uuid.NewString()
	for _, n := range []int{1, 64} {
		values := make([]any, n)
		for i := range values {
			values[i] = id
		}
		ids, raw, bad := hostOrderIDs(map[string]any{"hostIds": values, "extra": "ignored"})
		if bad != nil || len(ids) != n || len(raw) != n {
			t.Fatalf("valid list length %d", n)
		}
	}
	for _, tc := range []struct {
		body  any
		codes []string
	}{
		{nil, []string{"invalid_type"}}, {map[string]any{}, []string{"invalid_type"}},
		{map[string]any{"hostIds": []any{}}, []string{"too_small"}},
		{map[string]any{"hostIds": []any{false, "bad"}}, []string{"invalid_type", "invalid_format"}},
	} {
		_, _, r := hostOrderIDs(tc.body)
		if r == nil || r.Status != 400 {
			t.Fatal("missing refusal")
		}
		var codes []string
		for _, item := range r.Body["issues"].([]any) {
			codes = append(codes, item.(map[string]any)["code"].(string))
		}
		if !slices.Equal(codes, tc.codes) {
			t.Fatalf("issues %v", codes)
		}
	}
}
