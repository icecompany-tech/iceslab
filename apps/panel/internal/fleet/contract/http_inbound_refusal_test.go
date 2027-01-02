package contract

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestApplyInboundsMapsAdapterRefusalsOverMTLS(t *testing.T) {
	const binding = "7b2bd3fe-7fa1-4fa9-81c3-9c3803fe836f"
	for _, tc := range []struct {
		name     string
		status   int
		response string
		inbounds []wire.InboundDto
		wantErr  error
		wantACK  InboundACK
	}{
		{
			name: "adapter retirement failure", status: http.StatusServiceUnavailable,
			response: "{\"error\":\"ADAPTER_FAILED\",\"message\":\"synthetic diagnostic\"}",
			wantErr:  ErrInboundAdapterFailed,
		},
		{
			name: "existing adapter apply failure", status: http.StatusInternalServerError,
			response: "{\"error\":\"ADAPTER_FAILED\",\"message\":\"synthetic diagnostic\"}",
			wantErr:  ErrInboundAdapterFailed,
		},
		{
			name: "unknown unavailable code", status: http.StatusServiceUnavailable,
			response: "{\"error\":\"ADAPTER_FAILED_OTHER\"}", wantErr: ErrAgentUnconfirmed,
		},
		{
			name: "ambiguous unavailable code", status: http.StatusServiceUnavailable,
			response: "{\"error\":\"ADAPTER_FAILED\",\"error\":\"AWG_RETIREMENT_PENDING\"}", wantErr: ErrAgentUnconfirmed,
		},
		{
			name: "AWG retirement keeps partial receipt", status: http.StatusServiceUnavailable,
			response: "{\"error\":\"AWG_RETIREMENT_PENDING\",\"confirmedInboundIds\":[\"" + binding + "\"],\"rosterReceipt\":\"fixture-receipt\"}",
			inbounds: []wire.InboundDto{{ID: binding, Protocol: "xray"}},
			wantACK:  InboundACK{RetirementPending: true, Confirmed: &InboundReceipt{InboundIDs: []string{binding}, Token: "fixture-receipt"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pki := newTransportTestPKI(t)
			address := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
				if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.Method != http.MethodPost || r.URL.Path != "/applyInbounds" {
					t.Error("expected mTLS POST /applyInbounds")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				var request wire.ApplyInboundsRequest
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Inbounds) != len(tc.inbounds) {
					t.Error("unexpected inbound set")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.response)
			})
			transport, db := pki.transport(t, address)
			ack, err := transport.ApplyInbounds(t.Context(), db.id, wire.ApplyInboundsRequest{Inbounds: tc.inbounds})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
			if err != nil && strings.Contains(err.Error(), "synthetic diagnostic") {
				t.Fatal("adapter diagnostic escaped the transport")
			}
			if !reflect.DeepEqual(ack, tc.wantACK) {
				t.Fatal("unexpected inbound ACK")
			}
		})
	}
}

func TestApplyInboundsDaemonsRetiredOverMTLS(t *testing.T) {
	empty := []wire.InboundDto{}
	inbound := []wire.InboundDto{{ID: "fixture-inbound", Protocol: "xray"}}
	const header = "X-Iceslab-Retired"
	const generationHeader = "X-Iceslab-Retired-Generation"
	const generation = "3ab2ca71-6125-46a4-b77f-54f8651a9d33"
	const emptyACK = `{"ok":true,"applied":0,"skipped":0}`

	for _, tc := range []struct {
		name           string
		inbounds       []wire.InboundDto
		status         int
		reply          string
		headers        []string
		generations    []string
		wantRetired    bool
		wantGeneration uuid.UUID
		applied        int
		wantErr        error
	}{
		{name: "explicit empty with v1 proof only", inbounds: empty, status: 200, reply: emptyACK, headers: []string{"v1"}, wantRetired: true},
		{name: "canonical generation", inbounds: empty, status: 200, reply: emptyACK, headers: []string{"v1"}, generations: []string{generation}, wantRetired: true, wantGeneration: uuid.MustParse(generation)},
		{name: "uppercase generation", inbounds: empty, status: 200, reply: emptyACK, headers: []string{"v1"}, generations: []string{strings.ToUpper(generation)}, wantRetired: true},
		{name: "malformed generation", inbounds: empty, status: 200, reply: emptyACK, headers: []string{"v1"}, generations: []string{"invalid"}, wantRetired: true},
		{name: "zero generation", inbounds: empty, status: 200, reply: emptyACK, headers: []string{"v1"}, generations: []string{uuid.Nil.String()}, wantRetired: true},
		{name: "duplicate generation", inbounds: empty, status: 200, reply: emptyACK, headers: []string{"v1"}, generations: []string{generation, generation}, wantRetired: true},
		{name: "combined generation", inbounds: empty, status: 200, reply: emptyACK, headers: []string{"v1"}, generations: []string{generation + "," + generation}, wantRetired: true},
		{name: "generation without v1", inbounds: empty, status: 200, reply: emptyACK, generations: []string{generation}},
		{name: "old agent ACK", inbounds: empty, status: 200, reply: emptyACK},
		{name: "unknown proof version", inbounds: empty, status: 200, reply: emptyACK, headers: []string{"V1"}},
		{name: "duplicate header", inbounds: empty, status: 200, reply: emptyACK, headers: []string{"v1", "v1"}},
		{name: "combined header values", inbounds: empty, status: 200, reply: emptyACK, headers: []string{"v1,v1"}},
		{name: "nil inbounds", status: 200, reply: emptyACK, headers: []string{"v1"}},
		{name: "nonempty inbounds", inbounds: inbound, status: 200, reply: `{"ok":true,"applied":1,"skipped":0}`, headers: []string{"v1"}, applied: 1},
		{name: "invalid ACK counts", inbounds: empty, status: 200, reply: `{"ok":true,"applied":0,"skipped":1}`, headers: []string{"v1"}, wantErr: ErrAgentUnconfirmed},
		{name: "adapter failure", inbounds: empty, status: 503, reply: `{"error":"ADAPTER_FAILED"}`, headers: []string{"v1"}, wantErr: ErrInboundAdapterFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pki := newTransportTestPKI(t)
			address := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
				if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.Method != http.MethodPost || r.URL.Path != "/applyInbounds" {
					t.Error("expected mTLS POST /applyInbounds")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				var request wire.ApplyInboundsRequest
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil ||
					(request.Inbounds == nil) != (tc.inbounds == nil) || len(request.Inbounds) != len(tc.inbounds) {
					t.Error("unexpected inbound set")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				for _, value := range tc.headers {
					w.Header().Add(header, value)
				}
				for _, value := range tc.generations {
					w.Header().Add(generationHeader, value)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.reply)
			})
			transport, db := pki.transport(t, address)
			ack, err := transport.ApplyInbounds(t.Context(), db.id, wire.ApplyInboundsRequest{Inbounds: tc.inbounds})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
			if ack.DaemonsRetired != tc.wantRetired {
				t.Errorf("retirement proof = %t, want %t", ack.DaemonsRetired, tc.wantRetired)
			}
			if ack.RetirementGeneration != tc.wantGeneration {
				t.Errorf("retirement generation = %s, want %s", ack.RetirementGeneration, tc.wantGeneration)
			}
			if ack.Applied != tc.applied || ack.Skipped != 0 || ack.RetirementPending || ack.Confirmed != nil {
				t.Error("existing ACK fields changed")
			}
		})
	}
}
