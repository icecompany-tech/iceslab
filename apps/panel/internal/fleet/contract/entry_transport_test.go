package contract

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestEntryRosterEpoch(t *testing.T) {
	epoch := strings.Repeat("4a", 32)
	pki := newTransportTestPKI(t)
	var response atomic.Value
	address := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/entryRosterEpoch" {
			t.Error("wrong recovery endpoint")
		}
		_, _ = io.WriteString(w, response.Load().(string))
	})
	client, db := pki.transport(t, address)
	for _, tc := range []struct {
		body         string
		owned, valid bool
	}{
		{`{"epoch":"` + epoch + `","owned":true}`, true, true},
		{`{"owned":false,"epoch":"` + epoch + `"}`, false, true},
		{`{"epoch":"` + epoch + `","owned":null}`, false, false},
		{`{"epoch":"` + epoch + `","owned":"false"}`, false, false},
		{`{"epoch":"` + epoch + `","owned":false,"owned":true}`, false, false},
		{`{"owned":true}`, false, false},
		{`{"epoch":"x","owned":true}`, false, false},
	} {
		response.Store(tc.body)
		got, owned, err := client.EntryRosterEpoch(t.Context(), db.id)
		if (err == nil) != tc.valid || owned != tc.owned || (tc.valid && got != epoch) || (!tc.valid && got != "") {
			t.Fatalf("unexpected recovery response: owned=%v, err=%v", owned, err)
		}
	}
}

func TestEntryTransportState(t *testing.T) {
	type reply struct {
		status int
		body   string
	}
	var answer atomic.Pointer[reply]
	p := newTransportTestPKI(t)
	addr := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/entryDrawingState" || r.TLS == nil || r.TLS.ServerName != "localhost" {
			t.Error("incorrect entry state request")
		}
		b, err := io.ReadAll(r.Body)
		if err != nil || len(b) > 0 {
			t.Error("unexpected payload on state read")
		}
		v := answer.Load()
		w.WriteHeader(v.status)
		_, _ = io.WriteString(w, v.body)
	})
	tr, db := p.transport(t, addr)
	digest := strings.Repeat("fa", 32)
	legacy := `{"mode":"legacy","stateDigest":"` + digest + `"}`
	for _, tc := range []struct {
		name   string
		status int
		body   string
		err    error
	}{
		{"legacy", 200, legacy, nil}, {"handover", 200, strings.Replace(legacy, "legacy", "handover", 1), nil},
		{"unknown mode", 200, strings.Replace(legacy, "legacy", "other", 1), ErrAgentUnconfirmed},
		{"uppercase hash", 200, strings.Replace(legacy, digest, strings.ToUpper(digest), 1), ErrAgentUnconfirmed},
		{"short hash", 200, strings.Replace(legacy, digest, digest[2:], 1), ErrAgentUnconfirmed},
		{"duplicate", 200, strings.Replace(legacy, "{", `{"mode":"handover",`, 1), ErrAgentUnconfirmed},
		{"case variation", 200, strings.Replace(legacy, "stateDigest", "StateDigest", 1), ErrAgentUnconfirmed},
		{"unknown field", 200, strings.Replace(legacy, "{", `{"future":1,`, 1), ErrAgentUnconfirmed},
		{"trailing", 200, legacy + "{}", ErrAgentUnconfirmed}, {"oversize", 200, legacy + strings.Repeat(" ", maxUserAckBytes), ErrAgentUnconfirmed},
		{"missing", 404, "", ErrAgentUnsupported}, {"not implemented", 501, "", ErrAgentUnsupported},
		{"server unavailable", 503, `{"error":"private-marker"}`, ErrAgentUnconfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer.Store(&reply{tc.status, tc.body})
			got, err := tr.EntryState(t.Context(), db.id)
			if !errors.Is(err, tc.err) || err == nil && got != digest || err != nil && got != "" {
				t.Fatalf("unexpected state result: %v", err)
			}
			if err != nil && strings.Contains(err.Error(), "private-marker") {
				t.Fatal("agent data in error")
			}
		})
	}
	if _, err := tr.EntryState(t.Context(), uuid.Nil); !errors.Is(err, errInvalidUserCommand) {
		t.Fatal("nil target accepted")
	}
}

func TestEntryTransportGrantAcknowledgement(t *testing.T) {
	base := strings.Repeat("0b", 32)
	expected := strings.Repeat("c0", 32)
	drawing := wire.EntryDrawing{Mode: "handover", BaseDigest: base, RoutingRules: json.RawMessage(`[{"outboundTag":"route-a"}]`), Policy: json.RawMessage(`{"mode":"operator"}`)}
	digest, err := wire.EntryDrawingDigest(drawing)
	if err != nil {
		t.Fatal(err)
	}
	user := wire.AddUserRequest{UserID: strings.ToUpper(transportUser), Username: "fixture", InboundIDs: &[]string{"binding-a"}, Credentials: wire.ProtocolCredentials{HysteriaPassword: "private-test-marker"}}
	ack := strings.Replace(testAck, "}", `,"drawingDigest":"`+digest+`"}`, 1)
	type reply struct {
		status int
		body   string
	}
	var answer atomic.Pointer[reply]
	var calls atomic.Int32
	p := newTransportTestPKI(t)
	addr := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "POST" || r.URL.Path != "/reconcileEntryUser" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("wrong entry request endpoint")
		}
		var payload map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error("invalid command")
			return
		}
		if len(payload) != 6 || string(payload["userId"]) != strconv.Quote(transportUser) || string(payload["revision"]) != strconv.FormatInt(transportRevision, 10) ||
			string(payload["drawingDigest"]) != strconv.Quote(digest) || string(payload["expectedState"]) != strconv.Quote(expected) {
			t.Error("incorrect entry command identity")
		}
		var add wire.AddUserRequest
		if err := json.Unmarshal(payload["add"], &add); err != nil || add.UserID != transportUser || add.Username != user.Username || add.Credentials.HysteriaPassword != user.Credentials.HysteriaPassword || add.InboundIDs == nil || len(*add.InboundIDs) != 1 || (*add.InboundIDs)[0] != "binding-a" {
			t.Error("wrong nested grant")
		}
		var got wire.EntryDrawing
		if json.Unmarshal(payload["drawing"], &got) != nil {
			t.Error("invalid drawing")
		} else if hash, err := wire.EntryDrawingDigest(got); err != nil || hash != digest {
			t.Error("changed drawing")
		}
		w.Header().Set("X-IceSlab-AWG-Check", "1")
		v := answer.Load()
		w.WriteHeader(v.status)
		_, _ = io.WriteString(w, v.body)
	})
	tr, db := p.transport(t, addr)
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"exact", 200, ack, nil}, {"exact replay", 200, ack, nil},
		{"earlier revision", 200, strings.ReplaceAll(ack, "9007199254740993", "9007199254740992"), ErrAgentUnconfirmed},
		{"different drawing", 200, strings.ReplaceAll(ack, digest, base), ErrAgentUnconfirmed}, {"digest missing", 200, testAck, ErrAgentUnconfirmed},
		{"wrong user", 200, strings.Replace(ack, transportUser, uuid.Nil.String(), 1), ErrAgentUnconfirmed},
		{"duplicate digest", 200, strings.Replace(ack, "{", `{"drawingDigest":"`+digest+`",`, 1), ErrAgentUnconfirmed},
		{"extra property", 200, strings.Replace(ack, "{", `{"other":true,`, 1), ErrAgentUnconfirmed},
		{"duplicate ok", 200, strings.Replace(ack, "true", `false,"ok":true`, 1), ErrAgentUnconfirmed}, {"queued", 202, ack, ErrAgentUnconfirmed},
		{"stale", 409, `{"error":"STALE_REVISION","message":"private-test-marker"}`, ErrAgentUnconfirmed},
		{"state changed", 409, `{"error":"ENTRY_STATE_CONFLICT","message":"private-test-marker"}`, ErrAgentEntryStateConflict},
		{"duplicate error", 409, `{"error":"STALE_REVISION","error":"ENTRY_STATE_CONFLICT"}`, ErrAgentUnconfirmed},
		{"old agent", 404, "", ErrAgentUnsupported}, {"failed", 503, "private-test-marker", ErrAgentUnconfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer.Store(&reply{tc.status, tc.body})
			before := calls.Load()
			err := tr.AddEntryUser(t.Context(), db.id, user, transportRevision, expected, drawing, digest)
			if calls.Load() != before+1 || !errors.Is(err, tc.want) {
				t.Fatalf("unexpected acknowledgement: %v", err)
			}
			if errors.Is(err, ErrAgentEntryStateConflict) != (tc.want == ErrAgentEntryStateConflict) {
				t.Fatal("ambiguous CAS conflict")
			}
			if err != nil && strings.Contains(err.Error(), "private-test-marker") {
				t.Fatal("credential or remote message in error")
			}
		})
	}
	if !errors.Is(ErrAgentEntryStateConflict, ErrAgentUnconfirmed) {
		t.Fatal("CAS conflict must remain unconfirmed")
	}
	before := calls.Load()
	bad := drawing
	bad.RoutingRules = json.RawMessage(`{"not":"rules"}`)
	if !errors.Is(tr.AddEntryUser(t.Context(), db.id, user, 1, expected, bad, digest), errInvalidUserCommand) {
		t.Fatal("invalid drawing accepted")
	}
	if !errors.Is(tr.AddEntryUser(t.Context(), db.id, user, 1, strings.ToUpper(expected), drawing, digest), errInvalidUserCommand) {
		t.Fatal("invalid CAS digest accepted")
	}
	if !errors.Is(tr.AddEntryUser(t.Context(), db.id, user, 1, expected, drawing, base), errInvalidUserCommand) {
		t.Fatal("mismatched drawing digest accepted")
	}
	user.InboundIDs = nil
	if !errors.Is(tr.AddEntryUser(t.Context(), db.id, user, 1, expected, drawing, digest), errInvalidUserCommand) || calls.Load() != before {
		t.Fatal("invalid command reached the agent")
	}
}
