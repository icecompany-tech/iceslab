package panelsettings

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProbeChecksConfiguredSubscriptionRoute(t *testing.T) {
	status, ct, body := 404, "application/json", `{"error":"NOT_FOUND","message":"Subscription not found"}`
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != "iceslab-panel-probe/1" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			t.Error("incorrect probe headers")
		}
		w.Header().Set("Content-Type", ct)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	defer s.Close()
	call := func() probeReply { return probeAddress(t.Context(), s.Client(), s.URL+"/sub/probe-test") }
	if got := call(); !got.OK || got.CertExpiry == nil || got.Status != 404 || got.Error != "" {
		t.Fatal(got)
	}
	status, ct, body = 200, "text/html", "<html>panel</html>"
	if got := call(); got.OK || got.Error == "" || got.Status != 200 {
		t.Fatal(got)
	}
}
