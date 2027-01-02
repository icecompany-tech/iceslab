package hostinput

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"
)

func TestFastifyHostCreate(t *testing.T) {
	b, e := os.ReadFile("testdata/create.json")
	if e != nil {
		t.Fatal(e)
	}
	var cases []struct {
		Label    string
		Body     json.RawMessage
		Expected *Create
		Issues   []any
	}
	if e = json.Unmarshal(b, &cases); e != nil {
		t.Fatal(e)
	}
	for _, tc := range cases {
		t.Run(tc.Label, func(t *testing.T) {
			got, e := Parse(tc.Body)
			if tc.Expected != nil {
				if e != nil || !reflect.DeepEqual(&got, tc.Expected) {
					t.Fatalf("got %#v %v want %#v", got, e, tc.Expected)
				}
				return
			}
			var ve *ValidationError
			if !errors.As(e, &ve) {
				t.Fatal("expected refusal")
			}
			b, e := json.Marshal(ve.Issues)
			if e != nil {
				t.Fatal(e)
			}
			var actual []any
			if e = json.Unmarshal(b, &actual); e != nil {
				t.Fatal(e)
			}
			if !reflect.DeepEqual(actual, tc.Issues) {
				t.Errorf("issues %s differ from oracle %v", b, tc.Issues)
			}
		})
	}
}
