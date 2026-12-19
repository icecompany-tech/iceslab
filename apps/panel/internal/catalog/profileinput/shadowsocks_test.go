package profileinput

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
)

func TestShadowsocksMultiUserCiphers(t *testing.T) {
	for _, engine := range []string{"xray", "singbox"} {
		for _, method := range []string{"2022-blake3-aes-128-gcm", "2022-blake3-aes-256-gcm", "2022-blake3-chacha20-poly1305", "chacha20-ietf-poly1305", "aes-256-gcm", "aes-128-gcm"} {
			body := fmt.Sprintf(`{"name":"test","protocol":"shadowsocks","engine":"%s","config":{"method":"%s"}}`, engine, method)
			_, createErr := Parse([]byte(body))
			_, editErr := ConfigForEdit("shadowsocks", map[string]any{"method": method})
			for op, err := range map[string]error{"create": createErr, "edit": editErr} {
				if method != "2022-blake3-chacha20-poly1305" {
					if err != nil {
						t.Errorf("%s %s %s: %v", op, engine, method, err)
					}
					continue
				}
				path := []any{"method"}
				if op == "create" {
					path = []any{"config", "method"}
				}
				var invalid *ValidationError
				if !errors.As(err, &invalid) || len(invalid.Issues) != 1 || !reflect.DeepEqual(invalid.Issues[0]["path"], path) {
					t.Errorf("%s %s %s: expected validation at %v, got %v", op, engine, method, path, err)
				}
			}
		}
	}
	if _, err := Parse([]byte(`{"name":"inner","protocol":"shadowtls","config":{"ssMethod":"2022-blake3-chacha20-poly1305"}}`)); err != nil {
		t.Fatal(err)
	}
}
