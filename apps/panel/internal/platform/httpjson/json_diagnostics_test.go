package httpjson

import "testing"

func TestJSONParseMessage(t *testing.T) {
	for _, tt := range []struct{ raw, want string }{
		{"{", "Expected property name or '}' in JSON at position 1 (line 1 column 2)"},
		{"[", "Unexpected end of JSON input"},
		{"\r\n{\"🧊\":2,}", "Expected double-quoted property name in JSON at position 10 (line 2 column 9)"},
	} {
		if got := JSONParseMessage([]byte(tt.raw)); got != tt.want {
			t.Errorf("%q: %s", tt.raw, got)
		}
	}
}
