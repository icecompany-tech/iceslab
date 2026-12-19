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

func TestOversizeHostOrderReturnsOnlySizeIssue(t *testing.T) {
	for _, valid := range []int{0, 64} {
		list := make([]any, 65)
		for i := range list {
			if i < valid {
				list[i] = uuid.Nil.String()
			} else {
				list[i] = "bad"
			}
		}
		ids, raw, r := hostOrderIDs(map[string]any{"hostIds": list})
		if len(ids) != 0 || len(raw) != 0 || r == nil || r.Status != 400 {
			t.Fatal("oversize request accepted")
		}
		issues := r.Body["issues"].([]any)
		if len(issues) != 1 {
			t.Fatalf("oversize list: got %d issues", len(issues))
		}
		issue := issues[0].(map[string]any)
		if issue["code"] != "too_big" || issue["maximum"] != 64 || issue["message"] != "Too big: expected array to have <=64 items" || !slices.Equal(issue["path"].([]string), []string{"hostIds"}) {
			t.Fatal(issue)
		}
	}
}
