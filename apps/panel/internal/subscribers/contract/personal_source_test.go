package contract

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	catalog "github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

func TestPersonalSourceAssignmentRequiresUniquePersonalLease(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	user, group, product := uuid.New(), uuid.New(), uuid.New()
	grant := productaccess.Assignment{
		ID: uuid.New(), ProductID: product, UserID: user, Version: 1,
		LeaseID: uuid.New(), LeaseVersion: 2, ExpiresAt: now.Add(time.Minute),
	}
	foreign := grant
	foreign.ID, foreign.UserID = uuid.New(), uuid.New()
	otherProduct := grant
	otherProduct.ID, otherProduct.ProductID, otherProduct.Denied = uuid.New(), uuid.New(), true
	groupGrant := grant
	groupGrant.ID, groupGrant.UserID, groupGrant.SquadID = uuid.New(), uuid.Nil, group
	groupDeny := groupGrant
	groupDeny.ID, groupDeny.Denied, groupDeny.LeaseID, groupDeny.LeaseVersion = uuid.New(), true, uuid.Nil, 0
	foreignDeny := groupDeny
	foreignDeny.ID, foreignDeny.SquadID = uuid.New(), uuid.New()
	userDeny := grant
	userDeny.ID, userDeny.Denied, userDeny.LeaseID, userDeny.LeaseVersion = uuid.New(), true, uuid.Nil, 0
	expired := grant
	expired.ID, expired.ExpiresAt = uuid.New(), now
	revoked := grant
	revoked.ID, revoked.Revoked = uuid.New(), true
	duplicate := grant
	duplicate.ID = uuid.New()
	noVersion := grant
	noVersion.LeaseVersion = 0
	noLease := grant
	noLease.LeaseID, noLease.LeaseVersion = uuid.Nil, 0
	permanent := grant
	permanent.ExpiresAt = time.Time{}

	for _, tt := range []struct {
		name string
		rows []productaccess.Assignment
		want productaccess.Assignment
	}{
		{"personal", []productaccess.Assignment{grant}, grant},
		{"permanent assignment still needs a lease", []productaccess.Assignment{permanent}, permanent},
		{"unrelated and historical rows", []productaccess.Assignment{foreign, otherProduct, foreignDeny, revoked, expired, grant}, grant},
		{"squad allow only", []productaccess.Assignment{groupGrant}, productaccess.Assignment{}},
		{"deny in another membership", []productaccess.Assignment{grant, groupDeny}, productaccess.Assignment{}},
		{"user deny", []productaccess.Assignment{userDeny, grant}, productaccess.Assignment{}},
		{"expires at cutoff", []productaccess.Assignment{expired}, productaccess.Assignment{}},
		{"revoked", []productaccess.Assignment{revoked}, productaccess.Assignment{}},
		{"foreign user", []productaccess.Assignment{foreign}, productaccess.Assignment{}},
		{"missing lease version", []productaccess.Assignment{noVersion}, productaccess.Assignment{}},
		{"missing lease", []productaccess.Assignment{noLease}, productaccess.Assignment{}},
		{"two personal assignments to same lease", []productaccess.Assignment{grant, duplicate}, productaccess.Assignment{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := personalSourceAssignment(tt.rows, product, user, []uuid.UUID{group}, now)
			if got != tt.want || (tt.want.ID == uuid.Nil && !errors.Is(err, ErrPersonalSourceDenied)) ||
				(tt.want.ID != uuid.Nil && err != nil) {
				t.Fatalf("assignment = %v, err = %v", got.ID, err)
			}
		})
	}
}

func TestPersonalSourceGrantRequiresReachedManagedBinding(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	user, group, otherGroup := uuid.New(), uuid.New(), uuid.New()
	product, bindingID, node, profile := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	binding := productaccess.Binding{
		BindingID: bindingID, NodeID: node, ProfileID: profile, ProductID: product, Version: 1, Active: true,
	}
	served := catalog.ServedBinding{
		ID: bindingID, NodeID: node, ProfileID: profile, Protocol: "xray", HostIDs: []uuid.UUID{uuid.New()},
	}
	assignment := productaccess.Assignment{
		ID: uuid.New(), ProductID: product, UserID: user, Version: 1, LeaseID: uuid.New(), LeaseVersion: 1, ExpiresAt: now.Add(time.Hour),
	}
	retired := binding
	retired.Active = false
	wrongNode := binding
	wrongNode.NodeID = uuid.New()
	wrongProfile := binding
	wrongProfile.ProfileID = uuid.New()
	nonXray := served
	nonXray.Protocol = "hysteria"
	noHost := served
	noHost.HostIDs = nil

	for _, tt := range []struct {
		name        string
		bindings    []productaccess.Binding
		served      catalog.ServedBinding
		memberships []uuid.UUID
		allowed     bool
	}{
		{"exact eligible binding", []productaccess.Binding{binding}, served, []uuid.UUID{group}, true},
		{"legacy", nil, served, []uuid.UUID{group}, false},
		{"retired", []productaccess.Binding{retired}, served, []uuid.UUID{group}, false},
		{"wrong managed node", []productaccess.Binding{wrongNode}, served, []uuid.UUID{group}, false},
		{"wrong managed profile", []productaccess.Binding{wrongProfile}, served, []uuid.UUID{group}, false},
		{"ambiguous managed binding", []productaccess.Binding{binding, binding}, served, []uuid.UUID{group}, false},
		{"different protocol", []productaccess.Binding{binding}, nonXray, []uuid.UUID{group}, false},
		{"no enabled host", []productaccess.Binding{binding}, noHost, []uuid.UUID{group}, false},
		{"non-granting membership", []productaccess.Binding{binding}, served, []uuid.UUID{otherGroup}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reach := bindingReach{
				bySquad:  map[uuid.UUID][]catalog.ServedBinding{group: {tt.served}},
				products: &productaccess.Policy{Bindings: tt.bindings, Assignments: []productaccess.Assignment{assignment}},
			}
			got, err := reach.personalSourceGrant(user, bindingID, node, tt.memberships, now)
			if tt.allowed {
				if err != nil || got != assignment {
					t.Fatalf("exact private assignment was rejected: %v", err)
				}
				if reach.products.AllowedFor(user, bindingID, node, profile, tt.memberships, tt.memberships, now) {
					t.Fatal("private assignment also enabled ordinary delivery")
				}
			} else if !errors.Is(err, ErrPersonalSourceDenied) || got != (productaccess.Assignment{}) {
				t.Fatalf("unexpected grant: %v, %v", got.ID, err)
			}
		})
	}
}

func TestPersonalSourceUsesEffectiveVLESS(t *testing.T) {
	for _, tt := range []struct {
		name, base, override string
		engine               *string
		want                 bool
	}{
		{"default", "{}", "", nil, true},
		{"override VLESS", `{"subprotocol":"trojan"}`, `{"subprotocol":"vless"}`, new("xray"), true},
		{"override Trojan", `{"subprotocol":"vless"}`, `{"subprotocol":"trojan"}`, nil, false},
		{"explicit null", `{"subprotocol":"vmess"}`, `{"subprotocol":null}`, nil, true},
		{"unknown subtype", `{"subprotocol":7}`, "", nil, false},
		{"incompatible engine", "{}", "", new("singbox"), false},
		{"malformed override", "{}", "[]", nil, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := catalog.PushedBinding{Protocol: "xray", Engine: tt.engine, Config: []byte(tt.base), Overrides: []byte(tt.override)}
			if got := personalSourceVLESS(b); got != tt.want {
				t.Fatalf("eligible = %t, want %t", got, tt.want)
			}
		})
	}
}
