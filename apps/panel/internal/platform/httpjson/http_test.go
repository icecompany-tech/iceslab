package httpjson_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

func TestTheBytesAreJSONStringifys(t *testing.T) {
	w := httptest.NewRecorder()
	httpjson.Write(w, http.StatusForbidden, map[string]any{"error": "A<B>&C"})
	if got := w.Body.String(); got != `{"error":"A<B>&C"}` {
		t.Fatalf("%q", got)
	}
	if w.Code != http.StatusForbidden || w.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
}

func TestWhatCannotBeEncodedIsA500(t *testing.T) {
	w := httptest.NewRecorder()
	httpjson.Write(w, http.StatusOK, make(chan int))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("%d", w.Code)
	}
}
