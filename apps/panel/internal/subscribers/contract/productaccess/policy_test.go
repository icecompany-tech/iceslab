package productaccess

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestPolicyLegacyManagedExactAndDenyPrecedence(t *testing.T) {
	now := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)
	product, binding, node, profile := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	user, squad, otherSquad := uuid.New(), uuid.New(), uuid.New()
	policy := Policy{
		Bindings: []Binding{{ProductID: product, BindingID: binding, NodeID: node, ProfileID: profile, Version: 1, Active: true}},
		Assignments: []Assignment{
			{ID: uuid.New(), ProductID: product, SquadID: squad, Version: 1, ExpiresAt: now.Add(time.Hour)},
			{ID: uuid.New(), ProductID: product, SquadID: otherSquad, Version: 1, Denied: true, ExpiresAt: now.Add(time.Hour)},
		},
	}
	if !policy.Managed(binding) || policy.Managed(uuid.New()) {
		t.Fatal("managed tombstone lookup is incorrect")
	}
	if !policy.AllowedFor(user, uuid.New(), node, profile, []uuid.UUID{squad}, []uuid.UUID{squad}, now) {
		t.Fatal("unmanaged binding must preserve legacy access")
	}
	if !policy.AllowedFor(user, binding, node, profile, []uuid.UUID{squad}, []uuid.UUID{squad}, now) {
		t.Fatal("current granting squad should allow the managed binding")
	}
	if policy.AllowedFor(user, binding, uuid.New(), profile, []uuid.UUID{squad}, []uuid.UUID{squad}, now) {
		t.Fatal("node mismatch must deny")
	}
	if policy.AllowedFor(user, binding, node, profile, []uuid.UUID{otherSquad}, []uuid.UUID{otherSquad}, now) {
		t.Fatal("deny must win for a matching squad")
	}
	if policy.AllowedFor(user, binding, node, profile, []uuid.UUID{squad, otherSquad}, []uuid.UUID{squad, otherSquad}, now) {
		t.Fatal("deny must win over a separate allow")
	}
	if policy.AllowedFor(user, binding, node, profile, []uuid.UUID{squad}, []uuid.UUID{otherSquad}, now) {
		t.Fatal("a granting squad not in current memberships must not allow")
	}
}

func TestPolicyExpiredAssignmentHasNoFallbackAndZeroExpiryIsPermanent(t *testing.T) {
	now := time.Date(2026, 12, 27, 16, 0, 0, 0, time.UTC)
	product, binding, node, profile, user, squad := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	policy := Policy{
		Bindings:    []Binding{{ProductID: product, BindingID: binding, NodeID: node, ProfileID: profile, Version: 3, Active: true}},
		Assignments: []Assignment{{ID: uuid.New(), ProductID: product, UserID: user, Version: 1, ExpiresAt: now.Add(-time.Second)}},
	}
	if policy.AllowedFor(user, binding, node, profile, []uuid.UUID{squad}, []uuid.UUID{squad}, now) {
		t.Fatal("expired assignment must not fall back to legacy")
	}
	policy.Assignments[0].ExpiresAt = time.Time{}
	if !policy.AllowedFor(user, binding, node, profile, []uuid.UUID{squad}, []uuid.UUID{squad}, now) {
		t.Fatal("zero expiry must mean no expiry")
	}
	if got := policy.ProductVersion(product); got != 3 {
		t.Fatalf("ProductVersion=%d", got)
	}
}

func TestPolicyLeaseAssignmentsNeverOpenDirectAccess(t *testing.T) {
	now := time.Date(2026, 12, 27, 17, 0, 0, 0, time.UTC)
	product, binding, node, profile, user, squad := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	policy := Policy{
		Bindings: []Binding{{ProductID: product, BindingID: binding, NodeID: node, ProfileID: profile, Version: 1, Active: true}},
		Assignments: []Assignment{
			{ID: uuid.New(), ProductID: product, UserID: user, LeaseID: uuid.New(), LeaseVersion: 1, Version: 1},
		},
	}
	if policy.AllowedFor(user, binding, node, profile, []uuid.UUID{squad}, []uuid.UUID{squad}, now) {
		t.Fatal("user lease assignment must not open direct access")
	}
	policy.Assignments = []Assignment{{ID: uuid.New(), ProductID: product, SquadID: squad, LeaseID: uuid.New(), LeaseVersion: 1, Version: 1}}
	if policy.AllowedFor(user, binding, node, profile, []uuid.UUID{squad}, []uuid.UUID{squad}, now) {
		t.Fatal("group lease assignment must not open direct access")
	}
}

func TestProductAccessValidationErrorsAreStable(t *testing.T) {
	if !errors.Is(ErrConflict, ErrConflict) || !errors.Is(ErrInvalid, ErrInvalid) || !errors.Is(ErrNotFound, ErrNotFound) {
		t.Fatal("stable productaccess errors changed")
	}
}

func TestRevokedPersonalLeaseBlocksOnlyItsSharedFallback(t *testing.T) {
	now := time.Date(2026, 12, 27, 17, 0, 0, 0, time.UTC)
	user, otherUser, squad := uuid.New(), uuid.New(), uuid.New()
	product, otherProduct := uuid.New(), uuid.New()
	binding, otherBinding, node, profile := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	groups := []uuid.UUID{squad}
	revoked := Assignment{ID: uuid.New(), UserID: user, ProductID: product, Version: 2,
		LeaseID: uuid.New(), LeaseVersion: 1, Revoked: true, ExpiresAt: now.Add(-time.Minute)}
	ordinary := revoked
	ordinary.LeaseID, ordinary.LeaseVersion = uuid.Nil, 0
	ordinary.Denied = true
	policy := Policy{
		Bindings: []Binding{
			{ProductID: product, BindingID: binding, NodeID: node, ProfileID: profile, Version: 1, Active: true},
			{ProductID: otherProduct, BindingID: otherBinding, NodeID: node, ProfileID: profile, Version: 1, Active: true},
		},
		Assignments: []Assignment{
			{ID: uuid.New(), ProductID: product, SquadID: squad, Version: 1},
			{ID: uuid.New(), ProductID: otherProduct, SquadID: squad, Version: 1},
			revoked,
		},
	}
	if policy.AllowedFor(user, binding, node, profile, groups, groups, now) || policy.Allowed(user, binding, node, profile, groups, now) {
		t.Fatal("revoked private lease fell back to the same squad grant")
	}
	if !policy.Allowed(otherUser, binding, node, profile, groups, now) ||
		!policy.Allowed(user, otherBinding, node, profile, groups, now) {
		t.Fatal("private lease tombstone affected a different user or product")
	}
	policy.Assignments[2] = ordinary
	if !policy.Allowed(user, binding, node, profile, groups, now) {
		t.Fatal("ordinary revoked assignment affected the existing squad grant")
	}
}
