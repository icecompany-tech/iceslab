package contract

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestXraySocketOptionsRequireRendererReceipt(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		receipt      []string
		ok           bool
	}{
		{"legacy-empty", "{}", nil, true},
		{"legacy-null", `{"tcpUserTimeout":null,"tcpKeepAliveIdle":null,"tcpKeepAliveInterval":null}`, nil, true},
		{"legacy-timeout", `{"tcpUserTimeout":3000}`, nil, false},
		{"legacy-idle", `{"tcpKeepAliveIdle":2}`, nil, false},
		{"legacy-interval", `{"tcpKeepAliveInterval":1}`, nil, false},
		{"legacy-xhttp-defaults", `{"network":"SplitHTTP"}`, nil, false},
		{"wrong", `{"tcpUserTimeout":3000}`, []string{"v0"}, false},
		{"duplicate", `{"tcpUserTimeout":3000}`, []string{"v1", "v1"}, false},
		{"current", `{"tcpUserTimeout":3000}`, []string{"v1"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			pki := newTransportTestPKI(t)
			address := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var req wire.ApplyInboundsRequest
				if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.Method != "POST" || r.URL.RequestURI() != "/applyInbounds" ||
					json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Inbounds) != 2 || string(req.Inbounds[1].Config) != tc.config {
					t.Error("unexpected delivery")
					w.WriteHeader(400)
					return
				}
				for _, v := range tc.receipt {
					w.Header().Add("X-IceSlab-Xray-Sockopt", v)
				}
				_, _ = io.WriteString(w, `{"ok":true,"applied":2,"skipped":0}`)
			})
			tr, db := pki.transport(t, address)
			defer tr.CloseIdleConnections()
			ack, err := tr.ApplyInbounds(t.Context(), db.id, wire.ApplyInboundsRequest{Inbounds: []wire.InboundDto{
				{ID: "first", Protocol: "xray", Config: json.RawMessage("{}")},
				{ID: "second", Protocol: "xray", Engine: "xray", Config: json.RawMessage(tc.config)},
			}})
			if calls.Load() != 1 || tc.ok && (err != nil || ack.Applied != 2) || !tc.ok && (!errors.Is(err, ErrAgentUnconfirmed) || ack.Applied != 0) {
				t.Fatal("wrong renderer confirmation or retry")
			}
		})
	}
}

func TestXraySocketOptionsSelectEngineAcrossInboundPositions(t *testing.T) {
	jsonRaw := func(s string) json.RawMessage { return json.RawMessage(s) }
	for _, tc := range []struct {
		name     string
		inbounds []wire.InboundDto
		receipt  []string
		wantErr  bool
	}{
		{
			name: "explicit-xray-on-shared-protocol-first",
			inbounds: []wire.InboundDto{
				{ID: "first", Protocol: wire.ProtocolShadowsocks, Engine: wire.EngineXray, Config: jsonRaw(`{"tcpUserTimeout":3000}`)},
				{ID: "second", Protocol: wire.ProtocolXray, Engine: wire.EngineSingbox, Config: jsonRaw(`{}`)},
			},
			receipt: []string{"v0"}, wantErr: true,
		},
		{
			name: "native-shadowsocks-on-second",
			inbounds: []wire.InboundDto{
				{ID: "first", Protocol: wire.ProtocolTuic, Engine: wire.EngineSingbox, Config: jsonRaw(`{}`)},
				{ID: "second", Protocol: wire.ProtocolShadowsocks, Config: jsonRaw(`{"tcpKeepAliveIdle":2}`)},
			},
			wantErr: true,
		},
		{
			name:     "singbox-explicit-on-xray-protocol",
			inbounds: []wire.InboundDto{{ID: "first", Protocol: wire.ProtocolXray, Engine: wire.EngineSingbox, Config: jsonRaw(`{"tcpUserTimeout":3000}`)}},
		},
		{
			name:     "splithttp-lowercase",
			inbounds: []wire.InboundDto{{ID: "first", Protocol: wire.ProtocolXray, Config: jsonRaw(`{"network":"splithttp"}`)}},
			receipt:  []string{"v1"},
		},
		{
			name: "xhttp-uppercase-on-second",
			inbounds: []wire.InboundDto{
				{ID: "first", Protocol: wire.ProtocolShadowsocks, Config: jsonRaw(`{}`)},
				{ID: "second", Protocol: wire.ProtocolXray, Config: jsonRaw(`{"network":"XHTTP"}`)},
			},
			receipt: []string{"v0"}, wantErr: true,
		},
		{
			name:     "null-raw-does-not-require-receipt",
			inbounds: []wire.InboundDto{{ID: "first", Protocol: wire.ProtocolXray, Config: jsonRaw(`null`)}},
		},
		{
			name:     "comma-folded-v1-rejected",
			inbounds: []wire.InboundDto{{ID: "first", Protocol: wire.ProtocolXray, Config: jsonRaw(`{"tcpUserTimeout":3000}`)}},
			receipt:  []string{"v1, v1"}, wantErr: true,
		},
		{
			name:     "unexpected-version-case-rejected",
			inbounds: []wire.InboundDto{{ID: "first", Protocol: wire.ProtocolXray, Config: jsonRaw(`{"tcpUserTimeout":3000}`)}},
			receipt:  []string{"V1"}, wantErr: true,
		},
		{
			name: "mixed-xray-shadowsocks-full-count-without-v1",
			inbounds: []wire.InboundDto{
				{ID: "first", Protocol: wire.ProtocolXray, Config: jsonRaw(`{"tcpUserTimeout":3000}`)},
				{ID: "second", Protocol: wire.ProtocolShadowsocks, Config: jsonRaw(`{}`)},
			},
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			pki := newTransportTestPKI(t)
			address := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var req wire.ApplyInboundsRequest
				if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.Method != http.MethodPost ||
					r.URL.RequestURI() != "/applyInbounds" || json.NewDecoder(r.Body).Decode(&req) != nil ||
					len(req.Inbounds) != len(tc.inbounds) {
					t.Error("unexpected mTLS inbound delivery")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				for _, v := range tc.receipt {
					w.Header().Add("X-IceSlab-Xray-Sockopt", v)
				}
				_, _ = io.WriteString(w, `{"ok":true,"applied":`+fmt.Sprint(len(tc.inbounds))+`,"skipped":0}`)
			})
			tr, db := pki.transport(t, address)
			defer tr.CloseIdleConnections()
			ack, err := tr.ApplyInbounds(t.Context(), db.id, wire.ApplyInboundsRequest{Inbounds: tc.inbounds})
			if calls.Load() != 1 {
				t.Fatal("renderer receipt caused a retry")
			}
			if tc.wantErr {
				if !errors.Is(err, ErrAgentUnconfirmed) || (ack != InboundACK{}) {
					t.Fatal("invalid renderer receipt was accepted")
				}
				return
			}
			if err != nil || ack.Applied != len(tc.inbounds) || ack.Skipped != 0 {
				t.Fatal("valid engine-specific renderer receipt was rejected")
			}
		})
	}
}
