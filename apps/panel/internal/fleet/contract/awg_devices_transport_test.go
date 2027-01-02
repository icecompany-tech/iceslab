package contract

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func awgDeviceTransportSnapshot() wire.AWGDeviceSnapshot {
	return wire.AWGDeviceSnapshot{
		UserID:        "7b2bd3fe-7fa1-4fa9-81c3-9c3803fe836f",
		ProfileID:     "8b2bd3fe-7fa1-4fa9-81c3-9c3803fe836f",
		BindingID:     "9b2bd3fe-7fa1-4fa9-81c3-9c3803fe836f",
		Version:       3,
		BindingDigest: strings.Repeat("a", 64),
		Devices: []wire.AWGDevice{{
			DeviceID:  "ab2bd3fe-7fa1-4fa9-81c3-9c3803fe836f",
			PublicKey: "BAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
			AllowedIP: "10.66.66.42",
		}},
	}
}

func awgDeviceACK(t *testing.T, command wire.AWGDeviceSnapshot) string {
	t.Helper()
	raw, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(wire.AWGDeviceSnapshotACK{
		OK:        true,
		UserID:    command.UserID,
		ProfileID: command.ProfileID,
		BindingID: command.BindingID,
		Version:   command.Version,
		Digest:    wire.AWGDeviceSnapshotDigest(raw),
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestAWGDevicesTransportUsesPinnedMTLSAndRawDigest(t *testing.T) {
	pki := newTransportTestPKI(t)
	command := awgDeviceTransportSnapshot()
	var gotRaw []byte
	address := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.Method != http.MethodPost || r.URL.Path != wire.AWGDevicesPath {
			t.Error("AWG devices request lost pinned mTLS or route")
		}
		var err error
		gotRaw, err = io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		var got wire.AWGDeviceSnapshot
		if json.Unmarshal(gotRaw, &got) != nil || got.UserID != command.UserID || got.Version != command.Version {
			t.Error("AWG device snapshot changed on wire")
		}
		_, _ = w.Write([]byte(awgDeviceACK(t, command)))
	})
	_, db := pki.transport(t, address)
	transport, err := NewInboundTransport(t.Context(), NewNodes(db), db.id, address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(transport.CloseIdleConnections)
	if err := transport.ReconcileAWGDevices(t.Context(), db.id, command); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(command)
	if err != nil || string(gotRaw) != string(raw) {
		t.Fatal("request digest was not computed from the exact request bytes")
	}
}

func TestAWGDevicesTransportRejectsUnsupportedStaleAndMalformedACK(t *testing.T) {
	pki := newTransportTestPKI(t)
	command := awgDeviceTransportSnapshot()
	status, body := http.StatusOK, awgDeviceACK(t, command)
	address := pki.serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
	_, db := pki.transport(t, address)
	transport, err := NewInboundTransport(t.Context(), NewNodes(db), db.id, address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(transport.CloseIdleConnections)
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{name: "unsupported not found", status: http.StatusNotFound, want: ErrAgentAWGDevicesUnsupported},
		{name: "unsupported method", status: http.StatusMethodNotAllowed, want: ErrAgentAWGDevicesUnsupported},
		{name: "stale conflict", status: http.StatusConflict, want: ErrAgentAWGDevicesStale},
		{name: "wrong digest", status: http.StatusOK, body: strings.Replace(body, "a", "b", 1), want: ErrAgentUnconfirmed},
		{name: "false", status: http.StatusOK, body: strings.Replace(body, "true", "false", 1), want: ErrAgentUnconfirmed},
		{name: "extra field", status: http.StatusOK, body: strings.Replace(body, "{", `{"extra":true,`, 1), want: ErrAgentUnconfirmed},
		{name: "duplicate version", status: http.StatusOK, body: strings.Replace(body, "}", `,"version":3}`, 1), want: ErrAgentUnconfirmed},
		{name: "trailing", status: http.StatusOK, body: body + "{}", want: ErrAgentUnconfirmed},
		{name: "queued", status: http.StatusAccepted, body: body, want: ErrAgentUnconfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status = tc.status
			body = tc.body
			if err := transport.ReconcileAWGDevices(t.Context(), db.id, command); !errors.Is(err, tc.want) {
				t.Fatalf("err=%v, want %v", err, tc.want)
			}
		})
	}
	if err := transport.ReconcileAWGDevices(t.Context(), uuid.Nil, command); !errors.Is(err, wire.ErrInvalidAWGDeviceSnapshot) {
		t.Fatalf("nil node error=%v", err)
	}
}
