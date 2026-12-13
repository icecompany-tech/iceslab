package app

import (
	"encoding/base64"
	"encoding/json"
	"strconv"
	"testing"
)

func TestAWG3NodeMaterial(t *testing.T) {
	keys := map[string]bool{}
	for range 64 {
		raw, err := newAWG3Geometry()
		if err != nil {
			t.Fatal(err)
		}
		var v map[string]any
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatal(err)
		}
		key, _ := v["headerProtectionKey"].(string)
		b, err := base64.StdEncoding.DecodeString(key)
		if err != nil || len(b) != 32 || keys[key] {
			t.Fatal("invalid or reused node key")
		}
		keys[key] = true
		ids := map[uint64]bool{}
		for _, name := range []string{"h1", "h2", "h3", "h4"} {
			val, _ := v[name].(string)
			n, err := strconv.ParseUint(val, 10, 31)
			if err != nil || n < 16 || ids[n] {
				t.Fatal("invalid or duplicate identifier")
			}
			ids[n] = true
		}
	}
}
