package namedoutbounds

import (
	"encoding/json"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/routing/namedoutbounds/sqlcgen"
)

func TestStoredConfigMatchesPrismaJSONNumbers(t *testing.T) {
	const input = `{"n":[9007199254740993,1.23456789012345678901,{"over":1e309,"under":-1e-999,"zero":-0}]}`
	const want = `{"n":[9007199254740992,1.2345678901234567,{"over":null,"under":0,"zero":0}]}`
	row, err := toOutbound(sqlcgen.NamedOutbound{Config: []byte(input)})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(row.Config)
	if err != nil || string(raw) != want {
		t.Fatalf("unexpected config numbers: %s (%v)", raw, err)
	}
}
