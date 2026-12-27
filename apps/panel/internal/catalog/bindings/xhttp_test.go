package bindings

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate"
)

func TestXHTTPBindingEffectiveOptions(t *testing.T) {
	for _, tc := range []struct {
		name, config  string
		overrides     map[string]any
		source, field string
	}{
		{"stored profile", `{"network":"xhttp","tcpKeepAliveIdle":60}`, nil, "config", "tcpKeepAliveIdle"},
		{"transport override", `{"network":"ws","tcpUserTimeout":15000}`, map[string]any{"network": "SplitHTTP"}, "config", "tcpUserTimeout"},
		{"wrong type", `{"network":"xhttp"}`, map[string]any{"tcpKeepAliveInterval": "synthetic-value"}, "overrides", "tcpKeepAliveInterval"},
		{"explicit zero", `{"network":"xhttp"}`, map[string]any{"tcpUserTimeout": float64(0)}, "overrides", "tcpUserTimeout"},
		{"cleared", `{"network":"xhttp","tcpKeepAliveIdle":90}`, map[string]any{"tcpKeepAliveIdle": nil}, "", ""},
		{"corrected", `{"network":"xhttp","tcpUserTimeout":1000}`, map[string]any{"tcpUserTimeout": float64(120000)}, "", ""},
		{"overridden transport", `{"network":"xhttp","tcpKeepAliveIdle":30}`, map[string]any{"network": "raw"}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkXHTTPBinding("xray", []byte(tc.config), tc.overrides)
			if tc.field == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var refused *hostcreate.Refusal
			if !errors.As(err, &refused) || refused.Status != 400 || !reflect.DeepEqual(refused.Body["path"], []any{tc.source, tc.field}) {
				t.Fatal("expected field-specific binding refusal")
			}
			raw, e := json.Marshal(refused.Body)
			if e != nil || strings.Contains(string(raw), "synthetic-value") {
				t.Fatal("binding refusal must not echo input")
			}
		})
	}
}
