package contract

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// Exercise the admission boundary through mTLS. A missing versioned endpoint
// must never trigger a retry on a legacy route that might mutate the peer.
func TestMembershipReceiptCompatibility(t *testing.T) {
	base := strings.Repeat("ab", 32)
	drawing := wire.EntryDrawing{Mode: "handover", BaseDigest: base, RoutingRules: json.RawMessage("[]"), Policy: json.RawMessage("{}")}
	digest, err := wire.EntryDrawingDigest(drawing)
	if err != nil {
		t.Fatal(err)
	}
	entryAck := strings.Replace(testAck, "}", `,"drawingDigest":"`+digest+`"}`, 1)
	marked := []string{"1"}
	const direct = "/reconcileUser"
	const entry = "/reconcileEntryUser"
	const awgRefusal = `{"error":"AWG_CHECK_UNAVAILABLE","message":"fixture-private-marker"}`

	type receiptCase struct {
		name, operation, ip, ip3, path string
		status                         int
		body                           string
		markers                        []string
		want                           error
	}
	var current atomic.Pointer[receiptCase]
	var calls atomic.Int32
	pki := newTransportTestPKI(t)
	address := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		tc := current.Load()
		if r.Method != http.MethodPost || r.URL.Path != tc.path {
			t.Errorf("got %s %s, want POST %s", r.Method, r.URL.Path, tc.path)
		}
		var command reconcileEntryCommand
		if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
			t.Error("invalid command JSON")
		} else if command.UserID != transportUser || command.Revision != transportRevision {
			t.Error("wrong user or revision")
		} else if tc.operation == "remove" {
			if command.Add != nil {
				t.Error("grant on absolute remove")
			}
		} else if command.Add == nil || command.Add.Credentials.AmneziaWGAllowedIP != tc.ip || command.Add.Credentials.AmneziaWGAllowedIP3 != tc.ip3 ||
			command.Add.InboundIDs == nil || len(*command.Add.InboundIDs) != 1 || (*command.Add.InboundIDs)[0] != "binding-a" {
			t.Error("unexpected grant payload or scope")
		}
		if tc.operation == "entry" && command.DrawingDigest != digest {
			t.Error("wrong drawing digest in request")
		}
		for _, value := range tc.markers {
			w.Header().Add("X-IceSlab-AWG-Check", value)
		}
		w.WriteHeader(tc.status)
		_, _ = io.WriteString(w, tc.body)
	})
	client, db := pki.transport(t, address)
	for _, tc := range []receiptCase{
		{"legacy partial grant", "add", "", "", direct, 200, testAck, nil, ErrAgentLegacyReceipt},
		{"legacy absolute remove", "remove", "", "", direct, 200, testAck, nil, ErrAgentLegacyReceipt},
		{"legacy entry grant", "entry", "", "", entry, 200, entryAck, nil, ErrAgentLegacyReceipt},
		{"marked partial grant", "add", "", "", direct, 200, testAck, marked, nil},
		{"marked absolute remove", "remove", "", "", direct, 200, testAck, marked, nil},
		{"AWG 1 grant", "add", "10.0.0.2", "", "/v2" + direct, 200, testAck, marked, nil},
		{"AWG 3 grant", "add", "", "10.1.0.2", "/v2" + direct, 200, testAck, marked, nil},
		{"AWG entry grant", "entry", "10.0.0.2", "", "/v2" + entry, 200, entryAck, marked, nil},
		{"AWG entry both generations", "entry", "10.0.0.2", "10.1.0.2", "/v2" + entry, 200, entryAck, marked, nil},
		{"AWG path absent", "add", "10.0.0.2", "", "/v2" + direct, 404, "", nil, ErrAgentAWGUnsupported},
		{"AWG entry path absent", "entry", "", "10.1.0.2", "/v2" + entry, 404, "", nil, ErrAgentAWGUnsupported},
		{"ordinary path absent", "add", "", "", direct, 404, "", nil, ErrAgentUnsupported},
		{"AWG path refused operation", "add", "10.0.0.2", "", "/v2" + direct, 501, "", nil, ErrAgentUnsupported},
		{"AWG entry state changed", "entry", "", "10.1.0.2", "/v2" + entry, 409, `{"error":"ENTRY_STATE_CONFLICT"}`, nil, ErrAgentEntryStateConflict},
		{"AWG proof unavailable", "add", "10.0.0.2", "", "/v2" + direct, 503, awgRefusal, nil, ErrAgentAWGCheckUnavailable},
		{"entry AWG proof unavailable", "entry", "", "10.1.0.2", "/v2" + entry, 503, awgRefusal, nil, ErrAgentAWGCheckUnavailable},
		{"legacy path with proof error", "remove", "", "", direct, 503, awgRefusal, nil, ErrAgentUnconfirmed},
		{"wrong proof error status", "entry", "", "10.1.0.2", "/v2" + entry, 409, awgRefusal, nil, ErrAgentUnconfirmed},
		{"AWG adapter failed", "add", "10.0.0.2", "", "/v2" + direct, 503, `{"error":"ADAPTER_FAILED"}`, nil, ErrAgentUnconfirmed},
		{"AWG error code prefix", "add", "10.0.0.2", "", "/v2" + direct, 503, `{"error":"AWG_CHECK_UNAVAILABLE_NOW"}`, nil, ErrAgentUnconfirmed},
		{"AWG malformed refusal", "entry", "", "10.1.0.2", "/v2" + entry, 503, awgRefusal + "{}", nil, ErrAgentUnconfirmed},
		{"AWG ambiguous refusal", "add", "10.0.0.2", "", "/v2" + direct, 503, `{"error":"ADAPTER_FAILED","error":"AWG_CHECK_UNAVAILABLE"}`, nil, ErrAgentUnconfirmed},
		{"AWG oversized refusal", "add", "10.0.0.2", "", "/v2" + direct, 503, awgRefusal + strings.Repeat(" ", maxUserAckBytes), nil, ErrAgentUnconfirmed},
		{"AWG refusal invalid UTF-8", "entry", "", "10.1.0.2", "/v2" + entry, 503, strings.Replace(awgRefusal, "fixture-private-marker", "\xff", 1), nil, ErrAgentUnconfirmed},
		{"AWG handler without marker", "add", "", "10.1.0.2", "/v2" + direct, 200, testAck, nil, ErrAgentLegacyReceipt},
		{"marker repeated", "remove", "", "", direct, 200, testAck, []string{"1", "1"}, ErrAgentLegacyReceipt},
		{"marker list", "add", "", "", direct, 200, testAck, []string{"1, 1"}, ErrAgentLegacyReceipt},
		{"unknown marker", "entry", "", "", entry, 200, entryAck, []string{"10"}, ErrAgentLegacyReceipt},
		{"stale unmarked receipt", "remove", "", "", direct, 200, strings.Replace(testAck, "9007199254740993", "1", 1), nil, ErrAgentUnconfirmed},
		{"wrong unmarked drawing", "entry", "", "", entry, 200, strings.Replace(entryAck, digest, base, 1), nil, ErrAgentUnconfirmed},
		{"invalid marked receipt", "add", "10.0.0.2", "", "/v2" + direct, 200, `{"ok":true}`, marked, ErrAgentUnconfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current.Store(&tc)
			before := calls.Load()
			user := wire.AddUserRequest{UserID: transportUser, InboundIDs: &[]string{"binding-a"}, Credentials: wire.ProtocolCredentials{
				XrayUUID: transportUser, AmneziaWGPublicKey: "fixture-key", AmneziaWGAllowedIP: tc.ip, AmneziaWGAllowedIP3: tc.ip3,
			}}
			var err error
			switch tc.operation {
			case "remove":
				err = client.RemoveUser(t.Context(), db.id, transportUser, transportRevision)
			case "add":
				err = client.AddUser(t.Context(), db.id, user, transportRevision)
			case "entry":
				err = client.AddEntryUser(t.Context(), db.id, user, transportRevision, base, drawing, digest)
			}
			if errors.Is(err, ErrAgentAWGCheckUnavailable) != (tc.want == ErrAgentAWGCheckUnavailable) || (err != nil && strings.Contains(err.Error(), "fixture-private-marker")) {
				t.Fatal("misclassified AWG proof status or leaked response text")
			}
			if !errors.Is(err, tc.want) || errors.Is(err, ErrAgentAWGUnsupported) != (tc.want == ErrAgentAWGUnsupported) || calls.Load() != before+1 {
				t.Fatalf("got %v after %d requests, want %v after one", err, calls.Load()-before, tc.want)
			}
		})
	}
	if !errors.Is(ErrAgentAWGCheckUnavailable, ErrAgentUnconfirmed) {
		t.Fatal("unavailable AWG proof must remain an unconfirmed operation")
	}
	if !errors.Is(ErrAgentAWGUnsupported, ErrAgentUnsupported) {
		t.Fatal("missing AWG route must also match unsupported operation")
	}
}
