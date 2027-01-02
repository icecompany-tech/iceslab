package contract

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestAWGDeviceLeaseTransport(t *testing.T) {
	pki := newTransportTestPKI(t)
	checkLeasePreflight(t, pki)
	snapshot := awgDeviceTransportSnapshot()
	for _, tc := range []struct {
		name   string
		revoke bool
		renew  bool
		status int
		edit   func(string) string
		want   error
	}{
		{name: "initial"},
		{name: "renewal", renew: true},
		{name: "retry after predecessor", renew: true},
		{name: "withdrawal", revoke: true},
		{name: "unsupported 404", status: http.StatusNotFound, want: ErrAgentAWGDevicesUnsupported},
		{name: "unsupported 405", status: http.StatusMethodNotAllowed, want: ErrAgentAWGDevicesUnsupported},
		{name: "unsupported 501", status: http.StatusNotImplemented, want: ErrAgentAWGDevicesUnsupported},
		{name: "stale conflict", status: http.StatusConflict, want: ErrAgentAWGDevicesStale},
		{name: "redirect", status: http.StatusTemporaryRedirect, want: ErrAgentUnconfirmed},
		{name: "queued", status: http.StatusAccepted, want: ErrAgentUnconfirmed},
		{name: "server error", status: http.StatusServiceUnavailable, want: ErrAgentUnconfirmed},
		{name: "old ACK", revoke: true, edit: func(ack string) string {
			return strings.Replace(ack, `,"expiresAt":0`, "", 1)
		}, want: ErrAgentUnconfirmed},
		{name: "stale ACK version", edit: func(ack string) string {
			return strings.Replace(ack, `"version":3`, `"version":2`, 1)
		}, want: ErrAgentUnconfirmed},
		{name: "stale ACK expiry", edit: func(ack string) string {
			return strings.Replace(ack, `"expiresAt":`, `"expiresAt":1`, 1)
		}, want: ErrAgentUnconfirmed},
		{name: "wrong digest", edit: func(ack string) string {
			return strings.Replace(ack, `"digest":"`, `"digest":"x`, 1)
		}, want: ErrAgentUnconfirmed},
		{name: "false ACK", edit: func(ack string) string {
			return strings.Replace(ack, `"ok":true`, `"ok":false`, 1)
		}, want: ErrAgentUnconfirmed},
		{name: "extra field", edit: func(ack string) string {
			return strings.Replace(ack, "{", `{"extra":true,`, 1)
		}, want: ErrAgentUnconfirmed},
		{name: "case alias", revoke: true, edit: func(ack string) string {
			return strings.Replace(ack, `"expiresAt"`, `"ExpiresAt"`, 1)
		}, want: ErrAgentUnconfirmed},
		{name: "duplicate expiry", revoke: true, edit: func(ack string) string {
			return strings.Replace(ack, "}", `,"expires\u0041t":0}`, 1)
		}, want: ErrAgentUnconfirmed},
		{name: "null zero expiry", revoke: true, edit: func(ack string) string {
			return strings.Replace(ack, `"expiresAt":0`, `"expiresAt":null`, 1)
		}, want: ErrAgentUnconfirmed},
		{name: "trailing JSON", edit: func(ack string) string {
			return ack + "{}"
		}, want: ErrAgentUnconfirmed},
		{name: "oversized ACK", edit: func(ack string) string {
			return ack + strings.Repeat(" ", maxUserAckBytes)
		}, want: ErrAgentUnconfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now().Unix()
			cmd := wire.AWGDeviceLease{Snapshot: snapshot, ExpiresAt: now + 90}
			if tc.renew {
				cmd.PreviousExpiresAt = now + 30
				if tc.name == "retry after predecessor" {
					cmd.PreviousExpiresAt = now - 1
				}
			}
			if tc.revoke {
				cmd.Snapshot.Devices = []wire.AWGDevice{}
				cmd.Snapshot.BindingDigest = ""
				cmd.ExpiresAt = 0
			}
			response := awgDeviceLeaseTestACK(t, cmd)
			if tc.edit != nil {
				response = tc.edit(response)
			}
			status := tc.status
			if status == 0 {
				status = http.StatusOK
			}
			tr, id, calls := awgDeviceLeaseTestTransport(t, pki, cmd, func(w http.ResponseWriter) {
				if status == http.StatusTemporaryRedirect {
					w.Header().Set("Location", wire.AWGDevicesPath)
				}
				w.WriteHeader(status)
				_, _ = io.WriteString(w, response)
			})
			if err := tr.ReconcileAWGDeviceLease(t.Context(), id, cmd); !errors.Is(err, tc.want) {
				t.Fatalf("ReconcileAWGDeviceLease error=%v, want %v", err, tc.want)
			}
			if got := calls.Load(); got != 1 {
				t.Fatalf("agent requests=%d, want 1", got)
			}
		})
	}
}

func TestAWGDeviceLeaseTransportRejectsInvalidCommand(t *testing.T) {
	cmd := wire.AWGDeviceLease{Snapshot: awgDeviceTransportSnapshot(), ExpiresAt: time.Now().Unix()}
	tr, id, calls := awgDeviceLeaseTestTransport(t, newTransportTestPKI(t), cmd, func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	if err := tr.ReconcileAWGDeviceLease(t.Context(), id, cmd); !errors.Is(err, wire.ErrInvalidAWGDeviceSnapshot) {
		t.Fatalf("expired command error=%v, want invalid", err)
	}
	cmd.ExpiresAt = time.Now().Unix() + 90
	if err := tr.ReconcileAWGDeviceLease(t.Context(), uuid.Nil, cmd); !errors.Is(err, wire.ErrInvalidAWGDeviceSnapshot) {
		t.Fatalf("nil node error=%v, want invalid", err)
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("agent requests=%d, want 0", got)
	}
}

func TestAWGDeviceLeaseTransportRejectsACKAtExpiry(t *testing.T) {
	pki := newTransportTestPKI(t)
	cmd := wire.AWGDeviceLease{Snapshot: awgDeviceTransportSnapshot(), ExpiresAt: time.Now().Unix() + 2}
	response := awgDeviceLeaseTestACK(t, cmd)
	tr, id, calls := awgDeviceLeaseTestTransport(t, pki, cmd, func(w http.ResponseWriter) {
		time.Sleep(time.Until(time.Unix(cmd.ExpiresAt, 0)))
		_, _ = io.WriteString(w, response)
	})
	if err := tr.ReconcileAWGDeviceLease(t.Context(), id, cmd); !errors.Is(err, ErrAgentUnconfirmed) {
		t.Fatalf("ACK at expiry error=%v, want unconfirmed", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("agent requests=%d, want 1", got)
	}
}

func awgDeviceLeaseTestACK(t *testing.T, cmd wire.AWGDeviceLease) string {
	t.Helper()
	raw, err := json.Marshal(cmd)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(wire.AWGDeviceLeaseACK{
		AWGDeviceSnapshotACK: wire.AWGDeviceSnapshotACK{
			OK:        true,
			UserID:    cmd.Snapshot.UserID,
			ProfileID: cmd.Snapshot.ProfileID,
			BindingID: cmd.Snapshot.BindingID,
			Version:   cmd.Snapshot.Version,
			Digest:    wire.AWGDeviceSnapshotDigest(raw),
		},
		ExpiresAt: cmd.ExpiresAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func checkLeasePreflight(t *testing.T, pki transportTestPKI) {
	t.Helper()
	profile, binding := uuid.New(), uuid.New()
	digest := strings.Repeat("1", 64)
	var calls atomic.Int32
	var saved atomic.Value
	address := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		var fields map[string]string
		if err != nil || r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.Method != "POST" || r.RequestURI != "/v3/checkAWGDeviceLease" || json.Unmarshal(raw, &fields) != nil || len(fields) != 4 || fields["profileId"] != profile.String() || fields["bindingId"] != binding.String() || fields["bindingDigest"] != digest || uuid.Validate(fields["nonce"]) != nil {
			t.Error("bad readiness challenge")
			w.WriteHeader(400)
			return
		}
		body := `{"ok":true,"digest":"` + wire.AWGDeviceSnapshotDigest(raw) + `"}`
		switch calls.Add(1) {
		case 1:
			saved.Store(body)
		case 2:
			body = saved.Load().(string)
		case 3:
			body = strings.Replace(body, "{", `{"ok":true,`, 1)
		case 4:
			w.WriteHeader(404)
			return
		default:
			t.Error("unexpected retry")
		}
		_, _ = io.WriteString(w, body)
	})
	_, db := pki.transport(t, address)
	tr, err := NewInboundTransport(t.Context(), NewNodes(db), db.id, address)
	if err != nil {
		t.Fatal(err)
	}
	defer tr.CloseIdleConnections()
	for i := 1; i <= 4; i++ {
		verify, err := tr.CheckAWGDeviceLease(t.Context(), db.id, profile, binding, digest)
		if (i == 1) != (err == nil) || (i == 1) != (verify != nil) || calls.Load() != int32(i) {
			t.Fatalf("unexpected lease preflight %d", i)
		}
	}
}

func awgDeviceLeaseTestTransport(t *testing.T, pki transportTestPKI, cmd wire.AWGDeviceLease, respond func(http.ResponseWriter)) (*UserTransport, uuid.UUID, *atomic.Int32) {
	t.Helper()
	raw, err := json.Marshal(cmd)
	if err != nil {
		t.Fatal(err)
	}
	calls := new(atomic.Int32)
	address := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.Method != http.MethodPost ||
			r.RequestURI != "/v3/reconcileAWGDevices" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("request lost pinned mTLS, method, route or media type")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		got, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Equal(got, raw) {
			t.Error("request differs from json.Marshal(cmd)")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		respond(w)
	})
	_, db := pki.transport(t, address)
	tr, err := NewInboundTransport(t.Context(), NewNodes(db), db.id, address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tr.CloseIdleConnections)
	return tr, db.id, calls
}
