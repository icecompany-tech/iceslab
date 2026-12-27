package membership

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestPersonalMembershipFence(t *testing.T) {
	for _, tc := range []struct {
		name                                         string
		current, pending, invalidateFails, sendFails bool
		fence                                        int64
		want                                         []string
	}{
		{name: "confirmed owner retained", current: true},
		{name: "blocked user withdrawn", fence: 8, want: []string{"commit", "remove"}},
		{name: "pending not proof", current: true, pending: true, fence: 8, want: []string{"commit", "remove"}},
		{name: "failed commit no transport", invalidateFails: true, want: []string{"commit"}},
		{name: "old fence no transport", fence: 7, want: []string{"commit"}},
		{name: "lost ACK still invalidated", fence: 8, sendFails: true, want: []string{"commit", "remove"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			r := productaccess.PersonalReceipt{Revision: 7, Pending: tc.pending}
			got, err := settlePersonalSlot(r, tc.current, func() (int64, error) {
				calls = append(calls, "commit")
				if tc.invalidateFails {
					return 0, errors.New("commit failed")
				}
				return tc.fence, nil
			}, func(rev int64) error {
				calls = append(calls, "remove")
				if rev != 8 {
					t.Fatal("wrong membership fence")
				}
				if tc.sendFails {
					return errors.New("timeout")
				}
				return nil
			})
			if !reflect.DeepEqual(calls, tc.want) {
				t.Fatalf("operations %v", calls)
			}
			wantErr := tc.invalidateFails || tc.sendFails || tc.fence == 7
			if (err != nil) != wantErr {
				t.Fatalf("unexpected result %v", err)
			}
			if !wantErr && tc.want == nil && (got.State != "personal-retained" || got.Revision != 7 || got.Action != "") {
				t.Fatal("retention emitted ordinary command")
			}
			if !wantErr && tc.want != nil && (got.Action != "remove" || got.Revision != 8) {
				t.Fatal("missing withdrawal")
			}
		})
	}
}

func TestPersonalMembershipRequiresCurrentEvidence(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	exp := now.Add(time.Minute)
	r := productaccess.PersonalReceipt{
		AssignmentID: uuid.New(), BindingID: uuid.New(), UserID: uuid.New(), NodeID: uuid.New(),
		LeaseID: uuid.New(), AddressID: uuid.New(), XrayUUID: uuid.New(),
		AssignmentVersion: 2, BindingVersion: 3, LeaseVersion: 4, Revision: 7, ExpiresAt: exp.UnixMilli(),
	}
	product := uuid.New()
	grant := productaccess.Assignment{ID: r.AssignmentID, ProductID: product, UserID: r.UserID, Version: 2, LeaseID: r.LeaseID, LeaseVersion: 4, ExpiresAt: exp}
	binding := productaccess.Binding{ProductID: product, BindingID: r.BindingID, NodeID: r.NodeID, Version: 3, Active: true}
	source := exitrights.PersonalSource{AddressID: r.AddressID.String(), LocalIP: "10.0.0.1", PublicIP: "192.0.2.1", ExpiresAt: exp}
	addr := addressinventory.Address{ID: source.AddressID, LocalIP: source.LocalIP, PublicIP: source.PublicIP, State: "confirmed"}
	for _, name := range []string{"valid", "pending", "expiry boundary", "identity changed", "denied", "revoked", "lease version", "binding version", "assignment version", "lease shortened", "subscriber cutoff", "ambiguous binding", "two source leases", "address changed", "invalid local source", "unconfirmed address", "stale inventory"} {
		t.Run(name, func(t *testing.T) {
			receipt, g, s, identity := r, grant, source, r.XrayUUID
			p := &productaccess.Policy{Bindings: []productaccess.Binding{binding}, Assignments: []productaccess.Assignment{grant}}
			inv := addressinventory.Inventory{Status: "ready", NodeID: r.NodeID.String(), ObservedAt: now.Format(time.RFC3339), Addresses: []addressinventory.Address{addr}}
			switch name {
			case "pending":
				receipt.Pending = true
			case "expiry boundary":
				receipt.ExpiresAt = now.UnixMilli()
			case "identity changed":
				identity = uuid.New()
			case "denied":
				g.Denied = true
			case "revoked":
				g.Revoked = true
			case "lease version":
				g.LeaseVersion++
			case "binding version":
				p.Bindings[0].Version++
			case "assignment version":
				g.Version++
			case "lease shortened":
				s.ExpiresAt = exp.Add(-time.Millisecond)
			case "subscriber cutoff":
				g.ExpiresAt = exp.Add(-time.Millisecond)
			case "ambiguous binding":
				other := binding
				other.BindingID = uuid.New()
				p.Bindings = append(p.Bindings, other)
			case "two source leases":
				b, a := binding, grant
				b.ProductID, b.BindingID = uuid.New(), uuid.New()
				a.ProductID, a.ID, a.LeaseID = b.ProductID, uuid.New(), uuid.New()
				p.Bindings = append(p.Bindings, b)
				p.Assignments = append(p.Assignments, a)
			case "address changed":
				inv.Addresses[0].PublicIP = "192.0.2.2"
			case "invalid local source":
				s.LocalIP = "127.0.0.1"
				inv.Addresses[0].LocalIP = s.LocalIP
			case "unconfirmed address":
				inv.Addresses[0].State = "conflict"
			case "stale inventory":
				inv.ObservedAt = now.Add(-addressinventory.MaxAge).Format(time.RFC3339)
			}
			if currentPersonalSlot(receipt, g, p, identity, s, inv, now, false) != (name == "valid") {
				t.Fatal("unexpected retention decision")
			}
		})
	}
}

func TestSinglePersonalSlotMultiIsolationStillRejectsAmbiguity(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	r := productaccess.PersonalReceipt{
		AssignmentID: uuid.New(), BindingID: uuid.New(), UserID: uuid.New(), NodeID: uuid.New(),
		LeaseID: uuid.New(), LeaseVersion: 1, AssignmentVersion: 1, BindingVersion: 1,
	}
	product := uuid.New()
	grant := productaccess.Assignment{
		ID: r.AssignmentID, ProductID: product, UserID: r.UserID, Version: 1,
		LeaseID: r.LeaseID, LeaseVersion: r.LeaseVersion,
	}
	binding := productaccess.Binding{ProductID: product, BindingID: r.BindingID, NodeID: r.NodeID, Version: r.BindingVersion, Active: true}
	base := &productaccess.Policy{Bindings: []productaccess.Binding{binding}, Assignments: []productaccess.Assignment{grant}}

	differentUser := grant
	differentUser.ID, differentUser.UserID, differentUser.LeaseID = uuid.New(), uuid.New(), uuid.New()
	withDifferentUser := *base
	withDifferentUser.Assignments = append(append([]productaccess.Assignment{}, base.Assignments...), differentUser)
	if singlePersonalSlot(r, product, &withDifferentUser, now, false) {
		t.Fatal("single-source mode accepted another user's lease")
	}
	if !singlePersonalSlot(r, product, &withDifferentUser, now, true) {
		t.Fatal("multi-source mode rejected another user's distinct lease")
	}

	differentGrant := grant
	differentGrant.ID, differentGrant.LeaseID = uuid.New(), uuid.New()
	withSameUser := *base
	withSameUser.Assignments = append(append([]productaccess.Assignment{}, base.Assignments...), differentGrant)
	if singlePersonalSlot(r, product, &withSameUser, now, true) {
		t.Fatal("multi-source mode accepted two grants for one user")
	}

	sameLeaseOtherUser := grant
	sameLeaseOtherUser.ID, sameLeaseOtherUser.UserID = uuid.New(), uuid.New()
	withSameLease := *base
	withSameLease.Assignments = append(append([]productaccess.Assignment{}, base.Assignments...), sameLeaseOtherUser)
	if singlePersonalSlot(r, product, &withSameLease, now, true) {
		t.Fatal("multi-source mode accepted the same lease under another user")
	}
}

func TestPersonalRosterExcludesOnlyOwnersOnThisNode(t *testing.T) {
	node, personal, pending, other, ordinary := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	row := func(user uuid.UUID, ids ...string) subscribers.InboundRosterEntry {
		return subscribers.InboundRosterEntry{Request: wire.AddUserRequest{UserID: user.String(), InboundIDs: &ids}}
	}
	receipts := []productaccess.PersonalReceipt{
		{UserID: personal, NodeID: node}, {UserID: pending, NodeID: node, Pending: true}, {UserID: other, NodeID: uuid.New()},
	}
	rows := []subscribers.InboundRosterEntry{row(personal), row(pending, "another"), row(other), row(ordinary, "granted")}
	visible := ordinaryRoster(rows, receipts, node)
	if !reflect.DeepEqual(visible, rows[2:]) || len(ordinaryRoster(rows[:2], receipts, node)) != 0 {
		t.Fatal("incorrect roster partition")
	}
	for _, ack := range []*fleet.InboundReceipt{nil, {InboundIDs: []string{"granted"}}} {
		batch := inboundRosterBatch(visible, ack)
		if len(batch) != 2 || batch[0].UserID != other.String() || batch[1].UserID != ordinary.String() ||
			len(*batch[0].InboundIDs) != 0 || !reflect.DeepEqual(*batch[1].InboundIDs, []string{"granted"}) {
			t.Fatal("ordinary scope changed")
		}
	}
	var sent []uuid.UUID
	err := reconcileRosterRows([]uuid.UUID{other, ordinary}, rows, func(user uuid.UUID, add *wire.AddUserRequest) error {
		if (add == nil) != (user == other) {
			t.Fatal("incorrect retry action")
		}
		sent = append(sent, user)
		return nil
	})
	if err != nil || !reflect.DeepEqual(sent, []uuid.UUID{other, ordinary}) {
		t.Fatal("unexpected refused-row retry")
	}
}
