package cascades

import (
	"testing"

	"github.com/google/uuid"
)

func TestParseRotatePair(t *testing.T) {
	from, to := uuid.New(), uuid.New()
	tests := []struct {
		name string
		raw  string
		want bool
		err  string
	}{
		{name: "empty body means all", raw: "", want: false},
		{name: "null body means all", raw: "null", want: false},
		{name: "null IDs cannot rotate all", raw: `{"fromNodeId":null,"toNodeId":null}`, err: "fromNodeId must be a UUID"},
		{name: "empty IDs cannot rotate all", raw: `{"fromNodeId":"","toNodeId":""}`, err: "fromNodeId must be a UUID"},
		{name: "single null cannot rotate all", raw: `{"toNodeId":null}`, err: "fromNodeId and toNodeId go together"},
		{name: "pair", raw: `{"fromNodeId":"` + from.String() + `","toNodeId":"` + to.String() + `"}`, want: true},
		{name: "half pair", raw: `{"fromNodeId":"` + from.String() + `"}`, err: "fromNodeId and toNodeId go together"},
		{name: "unknown field", raw: `{"fromNodeId":"` + from.String() + `","toNodeId":"` + to.String() + `","extra":true}`, err: "invalid JSON body"},
		{name: "bad uuid", raw: `{"fromNodeId":"nope","toNodeId":"` + to.String() + `"}`, err: "fromNodeId must be a UUID"},
		{name: "trailing JSON", raw: `{}` + ` {}`, err: "invalid JSON body"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseRotatePair([]byte(tc.raw))
			if tc.err != "" {
				if err == nil || err.Error() != tc.err {
					t.Fatalf("error=%v, want %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if (got != nil) != tc.want {
				t.Fatalf("pair present=%t, want %t", got != nil, tc.want)
			}
			if tc.want && (got[0] != from || got[1] != to) {
				t.Fatalf("pair=%v, want %v,%v", got, from, to)
			}
		})
	}
}
