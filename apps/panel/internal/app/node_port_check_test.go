package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

func TestNodePortCheckUsesParsedBodyAndIgnoresUnknownFields(t *testing.T) {
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("port-check", "test"))
	api.UseMiddleware(httpjson.ParseBody)
	registerNodePortCheck(api, nodePortCheckWriter{})
	for _, tc := range []struct {
		name, body string
	}{
		{name: "unknown is ignored", body: `{"port":0,"transport":"tcp","future":true}`},
		{name: "null except is rejected", body: `{"port":443,"transport":"tcp","exceptBindingId":null}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/nodes/"+uuid.NewString()+"/port-check", bytes.NewBufferString(tc.body))
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			mux.ServeHTTP(res, req)
			if res.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s", res.Code, res.Body.String())
			}
		})
	}
}

func TestOtherTransportValue(t *testing.T) {
	holder := map[string]any{"kind": "profile", "name": "main", "port": 443, "transport": "tcp"}
	for _, tc := range []struct {
		name string
		in   map[string]any
		want string
	}{
		{name: "tcp holder for udp", in: holder, want: `{"holder":{"kind":"profile","name":"main","port":443,"transport":"tcp"}}`},
		{name: "udp holder for tcp", in: map[string]any{"kind": "core-service", "ownerKey": "api", "port": 443, "transport": "udp"}, want: `{"holder":{"kind":"core-service","ownerKey":"api","port":443,"transport":"udp"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := json.Marshal(otherTransportValue(tc.in))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
	got, err := json.Marshal(otherTransportValue(nil))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "null" {
		t.Fatalf("nil holder encoded as %s", got)
	}
}

func TestReservedPortsComplete(t *testing.T) {
	for _, raw := range []string{`null`, `{}`, `{"cores":[]}`, `{"cores":[{"name":"xray"}]}`, `{"cores":[{"name":"xray","reservedPorts":null}]}`, `{"cores":[{"name":"xray","reservedPorts":{}}]}`} {
		if reservedPortsComplete([]byte(raw)) {
			t.Fatalf("accepted partial inventory %s", raw)
		}
	}
	for _, raw := range []string{`{"cores":[{"name":"xray","reservedPorts":[]}]}`, `{"cores":[{"name":"xray","reservedPorts":[]},{"name":"singbox","reservedPorts":[]}]}`} {
		if !reservedPortsComplete([]byte(raw)) {
			t.Fatalf("rejected complete inventory %s", raw)
		}
	}
}
