package contract

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestXrayPartialReceiptRequiresRendererCompletion(t *testing.T) {
	for _, tc := range []struct {
		name    string
		config  string
		want    InboundACK
		wantErr bool
	}{
		{name: "legacy without mandatory settings", config: "{}", want: InboundACK{Applied: 1, Skipped: 1}},
		{name: "explicit TCP setting", config: `{"tcpUserTimeout":3000}`, wantErr: true},
		{name: "implicit XHTTP settings", config: `{"network":"SplitHTTP"}`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			pki := newTransportTestPKI(t)
			address := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var req wire.ApplyInboundsRequest
				if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.Method != http.MethodPost ||
					r.URL.Path != "/applyInbounds" || json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Inbounds) != 2 {
					t.Error("unexpected mTLS inbound delivery")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				found := false
				for _, inbound := range req.Inbounds {
					if inbound.Protocol == "xray" && string(inbound.Config) == tc.config {
						found = true
					}
				}
				if !found {
					t.Error("mandatory Xray configuration was not delivered")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("X-IceSlab-Xray-Sockopt", "v1")
				_, _ = io.WriteString(w, `{"ok":true,"applied":1,"skipped":1,"message":"fixture diagnostic"}`)
			})
			transport, db := pki.transport(t, address)
			defer transport.CloseIdleConnections()
			ack, err := transport.ApplyInbounds(t.Context(), db.id, wire.ApplyInboundsRequest{Inbounds: []wire.InboundDto{
				{ID: "first", Protocol: "xray", Config: json.RawMessage("{}")},
				{ID: "second", Protocol: "xray", Engine: "xray", Config: json.RawMessage(tc.config)},
			}})
			if calls.Load() != 1 {
				t.Fatal("partial receipt caused a retry")
			}
			if tc.wantErr {
				if !errors.Is(err, ErrAgentUnconfirmed) {
					t.Fatal("mandatory Xray partial receipt was accepted")
				}
				if !reflect.DeepEqual(ack, InboundACK{}) {
					t.Fatal("failed partial receipt returned an ACK")
				}
				if strings.Contains(err.Error(), "fixture diagnostic") {
					t.Fatal("agent response body leaked through the error")
				}
				return
			}
			if err != nil || !reflect.DeepEqual(ack, tc.want) {
				t.Fatal("legacy partial receipt changed")
			}
		})
	}
}

func TestApplyInboundsAWGRetirementKeepsOnlyConfirmedXray(t *testing.T) {
	const (
		awgID       = "fixture-awg"
		receipt     = "fixture-roster-receipt"
		requiredID  = "fixture-xray-required"
		hysteriaID  = "fixture-hysteria"
		singboxID   = "fixture-xray-singbox"
		legacyID    = "fixture-xray-legacy"
		shadowsocks = "fixture-shadowsocks"
	)
	for _, tc := range []struct {
		name             string
		inbounds         []wire.InboundDto
		confirmed        []string
		wantConfirmation bool
	}{
		{
			name: "required Xray is not confirmed by ordinary v1 header",
			inbounds: []wire.InboundDto{
				{ID: awgID, Protocol: "amneziawg"},
				{ID: requiredID, Protocol: "xray", Engine: "xray", Config: json.RawMessage(`{"tcpUserTimeout":3000}`)},
			},
			confirmed: []string{requiredID},
		},
		{
			name: "mixed scope is rejected instead of narrowed",
			inbounds: []wire.InboundDto{
				{ID: awgID, Protocol: "amneziawg"},
				{ID: requiredID, Protocol: "xray", Engine: "xray", Config: json.RawMessage(`{"tcpUserTimeout":3000}`)},
				{ID: hysteriaID, Protocol: "hysteria", Engine: "hysteria"},
			},
			confirmed: []string{requiredID, hysteriaID},
		},
		{
			name: "hysteria scope remains confirmed",
			inbounds: []wire.InboundDto{
				{ID: awgID, Protocol: "amneziawg"},
				{ID: requiredID, Protocol: "xray", Engine: "xray", Config: json.RawMessage(`{"tcpUserTimeout":3000}`)},
				{ID: hysteriaID, Protocol: "hysteria", Engine: "hysteria"},
			},
			confirmed: []string{hysteriaID}, wantConfirmation: true,
		},
		{
			name: "singbox Xray is independent",
			inbounds: []wire.InboundDto{
				{ID: awgID, Protocol: "amneziawg"},
				{ID: singboxID, Protocol: "xray", Engine: "singbox", Config: json.RawMessage(`{"tcpUserTimeout":3000}`)},
			},
			confirmed: []string{singboxID}, wantConfirmation: true,
		},
		{
			name: "legacy Xray without settings remains confirmed",
			inbounds: []wire.InboundDto{
				{ID: awgID, Protocol: "amneziawg"},
				{ID: legacyID, Protocol: "xray", Engine: "xray", Config: json.RawMessage(`{}`)},
			},
			confirmed: []string{legacyID}, wantConfirmation: true,
		},
		{
			name: "mandatory XHTTP is not confirmed",
			inbounds: []wire.InboundDto{
				{ID: awgID, Protocol: "amneziawg"},
				{ID: requiredID, Protocol: "xray", Engine: "xray", Config: json.RawMessage(`{"network":"SplitHTTP"}`)},
			},
			confirmed: []string{requiredID},
		},
		{
			name: "default Shadowsocks remains independent",
			inbounds: []wire.InboundDto{
				{ID: awgID, Protocol: "amneziawg"},
				{ID: shadowsocks, Protocol: "shadowsocks", Config: json.RawMessage(`{}`)},
			},
			confirmed: []string{shadowsocks}, wantConfirmation: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			pki := newTransportTestPKI(t)
			address := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var req wire.ApplyInboundsRequest
				if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.Method != http.MethodPost ||
					r.URL.Path != "/applyInbounds" || json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Inbounds) != len(tc.inbounds) {
					t.Error("unexpected mTLS retirement delivery")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("X-IceSlab-Xray-Sockopt", "v1")
				w.WriteHeader(http.StatusServiceUnavailable)
				response, _ := json.Marshal(struct {
					Error               string   `json:"error"`
					Message             string   `json:"message"`
					ConfirmedInboundIDs []string `json:"confirmedInboundIds"`
					RosterReceipt       string   `json:"rosterReceipt"`
				}{"AWG_RETIREMENT_PENDING", "fixture diagnostic", tc.confirmed, receipt})
				_, _ = w.Write(response)
			})
			transport, db := pki.transport(t, address)
			defer transport.CloseIdleConnections()
			ack, err := transport.ApplyInbounds(t.Context(), db.id, wire.ApplyInboundsRequest{Inbounds: tc.inbounds})
			if calls.Load() != 1 {
				t.Fatal("AWG retirement receipt caused a retry")
			}
			if err != nil {
				if strings.Contains(err.Error(), "fixture diagnostic") {
					t.Fatal("agent response body leaked through the error")
				}
				t.Fatal("AWG retirement receipt was not classified")
			}
			want := InboundACK{RetirementPending: true}
			if tc.wantConfirmation {
				want.Confirmed = &InboundReceipt{InboundIDs: tc.confirmed, Token: receipt}
			}
			if !reflect.DeepEqual(ack, want) {
				t.Fatal("AWG retirement confirmation scope was changed")
			}
		})
	}
}
