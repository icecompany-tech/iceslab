package contract

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func personalSourceTransportCommand() wire.PersonalSourceCommand {
	return wire.PersonalSourceCommand{
		UserID: uuid.NewString(), Revision: 17, BindingID: uuid.NewString(), XrayUUID: uuid.NewString(),
		LocalIP: "10.77.0.11", LeaseID: uuid.NewString(), LeaseVersion: 4, ExpiresAt: time.Now().UTC().Add(10 * time.Second).UnixMilli(),
	}
}

func personalSourceACK(cmd wire.PersonalSourceCommand) string {
	body, _ := json.Marshal(wire.PersonalSourceACK{OK: true, UserID: cmd.UserID, Revision: cmd.Revision, BindingID: cmd.BindingID, LeaseID: cmd.LeaseID, LeaseVersion: cmd.LeaseVersion, ExpiresAt: cmd.ExpiresAt})
	return string(body)
}

func TestPersonalSourceTransportUsesStrictMTLSRouteAndACK(t *testing.T) {
	pki := newTransportTestPKI(t)
	command := personalSourceTransportCommand()
	var gotPath string
	address := pki.serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.Method != http.MethodPost || r.URL.Path != wire.PersonalSourcePath {
			t.Error("personal source request lost mTLS or route")
		}
		gotPath = r.URL.Path
		var got wire.PersonalSourceCommand
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil || got != command {
			t.Error("personal source command changed on wire")
		}
		_ = json.NewEncoder(w).Encode(wire.PersonalSourceACK{OK: true, UserID: command.UserID, Revision: command.Revision, BindingID: command.BindingID, LeaseID: command.LeaseID, LeaseVersion: command.LeaseVersion, ExpiresAt: command.ExpiresAt})
	})
	transport, db := pki.transport(t, address)
	if err := transport.ReconcilePersonalSource(t.Context(), db.id, command); err != nil {
		t.Fatal(err)
	}
	if gotPath != wire.PersonalSourcePath {
		t.Fatalf("path=%q", gotPath)
	}
}

func TestPersonalSourceTransportRejectsUnsupportedStaleAndMalformedACK(t *testing.T) {
	pki := newTransportTestPKI(t)
	command := personalSourceTransportCommand()
	status, body := http.StatusOK, personalSourceACK(command)
	address := pki.serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
	transport, db := pki.transport(t, address)
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{name: "unsupported not found", status: http.StatusNotFound, body: "", want: ErrAgentPersonalSourceUnsupported},
		{name: "unsupported method", status: http.StatusMethodNotAllowed, body: "", want: ErrAgentPersonalSourceUnsupported},
		{name: "unsupported implementation", status: http.StatusNotImplemented, body: "", want: ErrAgentPersonalSourceUnsupported},
		{name: "stale conflict", status: http.StatusConflict, body: `{"error":"STALE_REVISION"}`, want: ErrAgentPersonalSourceStale},
		{name: "wrong case", status: http.StatusOK, body: strings.Replace(personalSourceACK(command), `"ok"`, `"OK"`, 1), want: ErrAgentUnconfirmed},
		{name: "extra local ip", status: http.StatusOK, body: strings.Replace(personalSourceACK(command), `}`, `,"localIp":"10.77.0.11"}`, 1), want: ErrAgentUnconfirmed},
		{name: "duplicate revision", status: http.StatusOK, body: strings.Replace(personalSourceACK(command), `}`, `,"revision":17}`, 1), want: ErrAgentUnconfirmed},
		{name: "wrong binding", status: http.StatusOK, body: strings.Replace(personalSourceACK(command), command.BindingID, uuid.NewString(), 1), want: ErrAgentUnconfirmed},
		{name: "false", status: http.StatusOK, body: strings.Replace(personalSourceACK(command), `true`, `false`, 1), want: ErrAgentUnconfirmed},
		{name: "trailing", status: http.StatusOK, body: personalSourceACK(command) + `{}`, want: ErrAgentUnconfirmed},
		{name: "wrong status", status: http.StatusAccepted, body: personalSourceACK(command), want: ErrAgentUnconfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, body = tc.status, tc.body
			if err := transport.ReconcilePersonalSource(t.Context(), db.id, command); !errors.Is(err, tc.want) {
				t.Fatalf("err=%v, want %v", err, tc.want)
			}
		})
	}
	expired := command
	expired.ExpiresAt = time.Now().UTC().Add(-time.Second).UnixMilli()
	if !errors.Is(transport.ReconcilePersonalSource(t.Context(), db.id, expired), wire.ErrInvalidPersonalSourceCommand) {
		t.Fatal("expired command reached transport")
	}
}
