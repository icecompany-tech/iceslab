package membership

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestReconcileOnlyRefusedRosterRows(t *testing.T) {
	grant, missing, empty, unaffected := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	users := []uuid.UUID{grant, missing, empty}
	row := func(id uuid.UUID, scope []string) subscribers.InboundRosterEntry {
		return subscribers.InboundRosterEntry{Request: wire.AddUserRequest{
			UserID: id.String(), InboundIDs: &scope, Credentials: wire.ProtocolCredentials{HysteriaPassword: "fresh-fixture"},
		}}
	}
	fresh := []subscribers.InboundRosterEntry{row(empty, []string{}), row(unaffected, []string{"other"}), row(grant, []string{"remaining"})}
	var sent []uuid.UUID
	send := func(user uuid.UUID, add *wire.AddUserRequest) error {
		sent = append(sent, user)
		if user == grant {
			if add == nil || add.UserID != grant.String() || add.Credentials.HysteriaPassword != "fresh-fixture" ||
				add.InboundIDs == nil || !slices.Equal(*add.InboundIDs, []string{"remaining"}) {
				t.Fatal("fresh scoped credentials missing")
			}
		} else if add != nil {
			t.Fatal("deleted or unentitled user received an add")
		}
		return nil
	}
	if err := reconcileRosterRows(users, fresh, send); err != nil || !slices.Equal(sent, users) {
		t.Fatalf("unexpected deliveries: %v", err)
	}
	unconfirmed := errors.New("unconfirmed")
	calls := 0
	err := reconcileRosterRows(users, fresh, func(uuid.UUID, *wire.AddUserRequest) error {
		calls++
		return unconfirmed
	})
	if !errors.Is(err, unconfirmed) || calls != 1 {
		t.Fatal("missing revision ACK did not stop the push")
	}
	sent = nil
	fresh[2].PendingAWG = true
	if err := reconcileRosterRows(users, fresh, send); err == nil || !slices.Equal(sent, users) {
		t.Fatal("pending peer either blocked withdrawal or completed the push")
	}
	sent = nil
	fresh[2].Request.InboundIDs = nil
	if err := reconcileRosterRows(users, fresh, send); err == nil || len(sent) != 0 {
		t.Fatal("accepted a nil scope")
	}
}

func TestInboundRosterBatchPreservesOnlyCompleteAddresslessGrants(t *testing.T) {
	a, b := uuid.NewString(), uuid.NewString()
	receipt := &fleet.InboundReceipt{Token: "fixture", InboundIDs: []string{b, a}}
	for _, tc := range []struct {
		name           string
		bindings, want []string
		ip, ip3        string
		keepKey        bool
	}{
		{name: "xray_only", bindings: []string{a}, want: []string{a}, keepKey: true},
		{name: "all_confirmed", bindings: []string{a, b}, want: []string{a, b}, keepKey: true},
		{name: "reduced", bindings: []string{a, "missing"}, want: []string{a}},
		{name: "removed", bindings: []string{"missing"}, want: []string{}},
		{name: "empty", bindings: []string{}, want: []string{}},
		{name: "awg", bindings: []string{a}, want: []string{a}, ip: "10.1.0.2"},
		{name: "awg3", bindings: []string{b}, want: []string{b}, ip3: "10.2.0.2"},
		{name: "both_generations", bindings: []string{a, b}, want: []string{a, b}, ip: "10.1.0.2", ip3: "10.2.0.2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			grant := wire.AddUserRequest{
				UserID: uuid.NewString(), InboundIDs: &tc.bindings,
				Credentials: wire.ProtocolCredentials{
					XrayUUID: uuid.NewString(), AmneziaWGPublicKey: "fixture-public-key",
					AmneziaWGAllowedIP: tc.ip, AmneziaWGAllowedIP3: tc.ip3,
				},
			}
			entries := []subscribers.InboundRosterEntry{{Request: grant}}
			ordinary := inboundRosterBatch(entries, nil)[0]
			bounded := inboundRosterBatch(entries, receipt)[0]
			if bounded.InboundIDs == nil || *bounded.InboundIDs == nil || !slices.Equal(*bounded.InboundIDs, tc.want) {
				t.Fatal("bounded projection lost explicit scope")
			}
			if ordinary.Credentials != grant.Credentials || entries[0].Request.Credentials != grant.Credentials {
				t.Fatal("projection mutated the original credentials")
			}
			if tc.keepKey {
				// The agent hashes the whole normalized grant, including credentials.
				if !reflect.DeepEqual(bounded, ordinary) || bounded.Credentials.AmneziaWGPublicKey == "" {
					t.Fatal("bounded projection changed the complete Xray grant")
				}
			} else if c := bounded.Credentials; c.AmneziaWGPublicKey != "" || c.AmneziaWGAllowedIP != "" || c.AmneziaWGAllowedIP3 != "" {
				t.Fatal("bounded projection retained WireGuard material")
			}
		})
	}
}
