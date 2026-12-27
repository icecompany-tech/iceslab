package profilehistory

import (
	"reflect"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/profileinput"
)

// A nil transaction and nil effects ensure the refusal precedes every DB
// write and the enqueue, even when the value was absent from the edit.
func TestXHTTPInheritedAndRestoredOptionsRefusedBeforeEffects(t *testing.T) {
	for _, tc := range []struct {
		name    string
		restore bool
		status  int
	}{
		{"switch from raw", false, 400},
		{"restore incompatible revision", true, 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var st editState
			st.row.Protocol = "xray"
			st.row.Enabled = true
			st.cfg = map[string]any{"network": "raw", "tcpUserTimeout": float64(1000)}
			cfg := map[string]any{"network": "xhttp", "security": "none"}
			var from *int32
			if tc.restore {
				from = new(int32(1))
				cfg["tcpUserTimeout"] = float64(1000)
			}
			_, revision, err := applyEdit(t.Context(), nil, nil, st, profileinput.Edit{"config": cfg}, nil, from, nil, nil)
			if err == nil || revision != 0 {
				t.Fatal("incompatible XHTTP revision accepted")
			}
			out := editFailure(err)
			if out.Status != tc.status || !reflect.DeepEqual(out.Body["path"], []any{"config", "tcpUserTimeout"}) {
				t.Fatal("missing field-specific refusal")
			}
			if st.cfg["network"] != "raw" || st.cfg["tcpUserTimeout"] != float64(1000) {
				t.Fatal("stored profile changed")
			}
		})
	}
}
