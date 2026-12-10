package templates

import (
	"encoding/json"
	"errors"
	"os"
	"testing"
)

func TestTemplateValidationAgainstFastify(t *testing.T) {
	raw, e := os.ReadFile("testdata/validation.json")
	if e != nil {
		t.Fatal(e)
	}
	var rows []struct {
		Type, Body, Message string
		Line, Column        int
	}
	if e = json.Unmarshal(raw, &rows); e != nil {
		t.Fatal(e)
	}
	for i, row := range rows {
		var bad *invalidTemplate
		if e = validateBody(row.Type, row.Body); !errors.As(e, &bad) || bad.Error() != row.Message || bad.line != row.Line || bad.column != row.Column {
			t.Errorf("case %d, %q: got %v want %s (%d,%d)", i, row.Body, e, row.Message, row.Line, row.Column)
		}
	}
}
