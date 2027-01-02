package profileinput

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"
)

func TestFastifyCreate(t *testing.T) {
	checkFastifyCreate(t, "testdata/create.json")
}
func TestUnicodeBoundaries(t *testing.T) { checkFastifyCreate(t, "testdata/unicode.json") }
func checkFastifyCreate(t *testing.T, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Label    string
		Body     json.RawMessage
		Expected *struct {
			Name, Protocol      string
			Description, Engine *string
			AwgProtocol         *int
			Enabled             bool
			Config              map[string]any
			RevisionSource      *string
		}
		Issues []any
	}
	if err = json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Label, func(t *testing.T) {
			got, err := Parse(tc.Body)
			if tc.Expected != nil {
				if err != nil || !reflect.DeepEqual(got, Create(*tc.Expected)) {
					t.Errorf("accepted payload: DTO differs or refused: %v", err)
				}
				return
			}
			var ve *ValidationError
			if !errors.As(err, &ve) {
				t.Fatal("expected refusal")
			}
			b, e := json.Marshal(ve.Issues)
			if e != nil {
				t.Fatal(e)
			}
			var issues []any
			if e = json.Unmarshal(b, &issues); e != nil {
				t.Fatal(e)
			}
			if !reflect.DeepEqual(issues, tc.Issues) {
				w, _ := json.Marshal(tc.Issues)
				t.Errorf("want %s\ngot %s", w, b)
			}
		})
	}
}
