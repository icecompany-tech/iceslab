package contract

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	userqueries "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users/sqlcgen"
)

func TestSharedSourceSquadMember(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	user, squad, other, stranger := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	for _, tc := range []struct {
		name, status, protocols string
		expiry, revoked         *time.Time
		memberships             []userqueries.MembershipsRow
		want                    bool
	}{
		{"current squad and Xray", "active", `["hysteria","xray"]`, nil, nil, []userqueries.MembershipsRow{{UserID: user, GroupID: squad}}, true},
		{"other squad", "active", `["xray"]`, nil, nil, []userqueries.MembershipsRow{{UserID: user, GroupID: other}}, false},
		{"other user in squad", "active", `["xray"]`, nil, nil, []userqueries.MembershipsRow{{UserID: stranger, GroupID: squad}}, false},
		{"disabled protocol", "active", `["hysteria"]`, nil, nil, []userqueries.MembershipsRow{{UserID: user, GroupID: squad}}, false},
		{"invalid protocol array", "active", `["xray",5]`, nil, nil, []userqueries.MembershipsRow{{UserID: user, GroupID: squad}}, false},
		{"expired at cutoff", "active", `["xray"]`, &now, nil, []userqueries.MembershipsRow{{UserID: user, GroupID: squad}}, false},
		{"revoked subscription", "active", `["xray"]`, nil, &now, []userqueries.MembershipsRow{{UserID: user, GroupID: squad}}, false},
		{"disabled user", "disabled", `["xray"]`, nil, nil, []userqueries.MembershipsRow{{UserID: user, GroupID: squad}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := userqueries.LiveUsersRow{ID: user, Status: tc.status, EnabledProtocols: []byte(tc.protocols), ExpireAt: tc.expiry, SubRevokedAt: tc.revoked}
			if got := sharedSourceSquadMember(account, tc.memberships, squad, now); got != tc.want {
				t.Fatalf("shared source membership = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSharedSourceSquadRequiresExactGrant(t *testing.T) {
	node, binding, profile, product, host := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	user, squad, other := uuid.New(), uuid.New(), uuid.New()
	managed := productaccess.Binding{ProductID: product, BindingID: binding, NodeID: node, ProfileID: profile, Version: 1, Active: true}
	correct := catalog.ServedBinding{ID: binding, NodeID: node, ProfileID: profile, Protocol: "xray", HostIDs: []uuid.UUID{host}}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	assignments := []productaccess.Assignment{
		{ID: uuid.New(), ProductID: product, SquadID: squad, Version: 1},
		{ID: uuid.New(), ProductID: product, UserID: user, LeaseID: uuid.New(), LeaseVersion: 1, Version: 1},
	}
	for _, tc := range []struct {
		name   string
		change func(*catalog.ServedBinding)
		want   bool
	}{
		{"exact grant despite ordinary lease fencing", func(*catalog.ServedBinding) {}, true},
		{"different binding", func(b *catalog.ServedBinding) { b.ID = uuid.New() }, false},
		{"different node", func(b *catalog.ServedBinding) { b.NodeID = uuid.New() }, false},
		{"different profile", func(b *catalog.ServedBinding) { b.ProfileID = uuid.New() }, false},
		{"different protocol", func(b *catalog.ServedBinding) { b.Protocol = "hysteria" }, false},
		{"no enabled host", func(b *catalog.ServedBinding) { b.HostIDs = nil }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := correct
			tc.change(&candidate)
			reach := bindingReach{
				bySquad:  map[uuid.UUID][]catalog.ServedBinding{squad: {candidate}, other: {correct}},
				products: &productaccess.Policy{Bindings: []productaccess.Binding{managed}, Assignments: assignments},
			}
			if _, err := reach.personalSourceGrant(user, binding, node, []uuid.UUID{squad, other}, now); err != nil {
				t.Fatalf("personal grant fixture failed: %v", err)
			}
			if reach.products.AllowedFor(user, binding, node, profile, []uuid.UUID{squad, other}, []uuid.UUID{squad}, now) {
				t.Fatal("ordinary grant must stay closed for the personal lease")
			}
			if got := reach.sharedSourceBindingReached(binding, node, squad); got != tc.want {
				t.Fatalf("named squad reach = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestVerifySharedSourceSquadRequiresTransaction(t *testing.T) {
	id := uuid.New()
	if err := VerifySharedSourceSquad(t.Context(), nil, id, id, id, id, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)); !errors.Is(err, ErrPersonalSourceDenied) {
		t.Fatalf("missing transaction returned %v", err)
	}
}
