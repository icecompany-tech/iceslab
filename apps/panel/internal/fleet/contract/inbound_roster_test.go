package contract

import (
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestInboundRosterRequiresExactRevisionRefusal(t *testing.T) {
	ids := []uuid.UUID{uuid.New(), uuid.New(), uuid.New()}
	success := func(i int) string { return `{"userId":"` + ids[i].String() + `","ok":true}` }
	refusal := func(i int) string {
		return `{"userId":"` + ids[i].String() + `","ok":false,"error":"MEMBERSHIP_REVISION_REQUIRED"}`
	}
	batch := func(rows ...string) string { return `{"results":[` + strings.Join(rows, ",") + `]}` }
	p := newTransportTestPKI(t)
	users := make([]wire.AddUserRequest, len(ids))
	for i, id := range ids {
		users[i].UserID = id.String()
	}
	valid := batch(refusal(0), success(1), refusal(2))
	var ordinary, bounded atomic.Int32
	address := p.serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/addUsers":
			ordinary.Add(1)
		case "/v2/addConfirmedUsers":
			bounded.Add(1)
		default:
			t.Error("unexpected reconcile from bulk transport")
		}
		_, _ = io.WriteString(w, valid)
	})
	tr, db := p.transport(t, address)
	err := tr.AddInboundRoster(t.Context(), db.id, users, nil)
	var required *MembershipRevisionRequired
	if !errors.Is(err, ErrAgentUnconfirmed) || !errors.As(err, &required) || !slices.Equal(required.UserIDs, []uuid.UUID{ids[0], ids[2]}) {
		t.Fatalf("unexpected revision refusal: %v", err)
	}
	err = tr.AddInboundRoster(t.Context(), db.id, users, &InboundReceipt{Token: "fixture", InboundIDs: []string{"binding"}})
	if !errors.Is(err, ErrAgentUnconfirmed) || errors.As(err, &required) {
		t.Fatal("bounded refusal allowed ordinary reconciliation")
	}
	for _, bad := range [][]wire.AddUserRequest{nil, make([]wire.AddUserRequest, 251), {{UserID: "invalid"}}, {users[0], users[0]}} {
		if !errors.Is(tr.AddInboundRoster(t.Context(), db.id, bad, nil), errInvalidUserCommand) {
			t.Fatal("invalid request reached the agent")
		}
	}
	if ordinary.Load() != 1 || bounded.Load() != 1 {
		t.Fatal("unexpected fallback or repeat")
	}
	if err := checkInboundRoster([]byte(batch(success(0), success(1), success(2))), ids, true); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"missing":                        batch(refusal(0), success(1)),
		"extra":                          batch(refusal(0), success(1), success(2), success(2)),
		"wrong_order":                    batch(refusal(0), success(2), success(1)),
		"duplicate_id":                   batch(refusal(0), success(1), refusal(0)),
		"wrong_error":                    strings.Replace(valid, "MEMBERSHIP_REVISION_REQUIRED", "FAIL", 1),
		"ordinary_failure_after_refusal": batch(refusal(0), success(1), strings.Replace(success(2), "true", "false", 1)),
		"unknown":                        strings.Replace(valid, `"results"`, `"unknown":0,"results"`, 1),
		"unknown_field":                  strings.Replace(valid, `"ok":true`, `"ok":true,"extra":0`, 1),
		"duplicate_error":                strings.Replace(valid, `"error"`, `"error":null,"error"`, 1),
		"duplicate_user":                 strings.Replace(valid, `"userId"`, `"userId":null,"userId"`, 1),
		"false_string":                   strings.Replace(valid, "false", `"false"`, 1),
		"success_with_error":             strings.Replace(valid, "false", "true", 1),
		"trailing":                       valid + "{}",
	} {
		t.Run(name, func(t *testing.T) {
			err := checkInboundRoster([]byte(body), ids, false)
			if !errors.Is(err, ErrAgentUnconfirmed) || errors.As(err, &required) {
				t.Fatalf("unsafe retry for malformed response: %v", err)
			}
		})
	}
}
