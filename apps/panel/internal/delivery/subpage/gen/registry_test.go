package gen

import "testing"

func TestValidateGlyphCatalogRejectsMalformedEntries(t *testing.T) {
	tests := []struct {
		name  string
		value orderedValue
	}{
		{"missing box", objectValue(member("bad", objectValue(member("body", orderedValue{kind: 's', scalar: []byte(`"x"`)}))))},
		{"missing body", objectValue(member("bad", objectValue(member("box", orderedValue{kind: 's', scalar: []byte(`"0 0 1 1"`)}))))},
		{"invalid ink", objectValue(member("bad", objectValue(member("box", orderedValue{kind: 's', scalar: []byte(`"0 0 1 1"`)}), member("body", orderedValue{kind: 's', scalar: []byte(`"x"`)}), member("ink", orderedValue{kind: '[', elems: []orderedValue{}}))))},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := ValidateGlyphCatalog(test.value); err == nil {
				t.Fatal("expected malformed glyph error")
			}
		})
	}
}
