package profileinput

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestXHTTPCreateAndEditRejectExplicitMismatch(t *testing.T) {
	for _, key := range []string{"tcpUserTimeout", "tcpKeepAliveIdle", "tcpKeepAliveInterval"} {
		t.Run(key, func(t *testing.T) {
			for _, value := range []any{float64(1), float64(0), float64(-1), "wrong type"} {
				config := map[string]any{"network": "xhttp", key: value}
				raw, err := json.Marshal(config)
				if err != nil {
					t.Fatal(err)
				}
				_, createErr := Parse(fmt.Appendf(nil, `{"name":"example","protocol":"xray","config":%s}`, raw))
				_, editErr := ConfigForEdit("xray", config)
				for operation, e := range map[string]error{"create": createErr, "edit": editErr} {
					var invalid *ValidationError
					if !errors.As(e, &invalid) || len(invalid.Issues) != 1 || !reflect.DeepEqual(invalid.Issues[0]["path"], []any{"config", key}) || !strings.Contains(invalid.Issues[0]["message"].(string), key) {
						t.Errorf("%s did not refuse %s with its exact path", operation, key)
					}
				}
			}
		})
	}
}

func TestXHTTPAllowsDefaultsAndOtherTransports(t *testing.T) {
	for _, raw := range []string{
		`{"network":"xhttp"}`,
		`{"network":"xhttp","tcpUserTimeout":null,"tcpKeepAliveIdle":120}`,
		`{"network":"xhttp","tcpUserTimeout":120000,"tcpKeepAliveIdle":120,"tcpKeepAliveInterval":30}`,
		`{"network":"raw","tcpUserTimeout":10,"tcpKeepAliveIdle":5,"tcpKeepAliveInterval":1}`,
		`{"network":"ws","tcpKeepAliveInterval":1}`,
	} {
		in, err := Parse(fmt.Appendf(nil, `{"name":"example","protocol":"xray","config":%s}`, raw))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ConfigForEdit("xray", in.Config); err != nil {
			t.Fatal(err)
		}
		if raw == `{"network":"xhttp"}` {
			if _, ok := in.Config["tcpUserTimeout"]; ok {
				t.Fatal("the parser rewrote an inherited default")
			}
		}
	}
}
