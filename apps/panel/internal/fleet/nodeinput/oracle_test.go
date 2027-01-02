package nodeinput

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"
)

// Fixtures are decisions of Fastify CreateNodeSchema.safeParse at bbcde699.
func TestFastifyCreateFixtures(t *testing.T) {
	checkFastifyCreate(t, "testdata/create.json")
}
func TestUnicodeBoundaries(t *testing.T) { checkFastifyCreate(t, "testdata/unicode.json") }
func checkFastifyCreate(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Label    string
		Body     json.RawMessage
		Expected *Create
		Issues   []any
	}
	dec := json.Unmarshal(b, &cases)
	if dec != nil {
		t.Fatal(dec)
	}
	for _, tc := range cases {
		t.Run(tc.Label, func(t *testing.T) {
			got, err := Parse(tc.Body)
			if tc.Expected != nil {
				// The Fastify DTO excludes internal request-order metadata.
				got.CoreVersionOrder = nil
				if err != nil || !reflect.DeepEqual(&got, tc.Expected) {
					t.Fatalf("expected %#v, got %#v, err %v", tc.Expected, got, err)
				}
				return
			}
			var ve *ValidationError
			if !errors.As(err, &ve) {
				t.Fatal("expected validation error", err)
			}
			encoded, err := json.Marshal(ve.Issues)
			if err != nil {
				t.Fatal(err)
			}
			var actual []any
			if err = json.Unmarshal(encoded, &actual); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(actual, tc.Issues) {
				want, _ := json.Marshal(tc.Issues)
				t.Errorf("want %s\n got %s", want, encoded)
			}
		})
	}
}
