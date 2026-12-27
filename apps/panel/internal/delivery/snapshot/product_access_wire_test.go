package snapshot

import (
	"bytes"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
)

func TestProductAccessWireNormalizesExpiryAndNeverExpandsExpiredGrant(t *testing.T) {
	now := time.Date(2026, 12, 27, 18, 0, 0, 0, time.UTC)
	zone := time.FixedZone("odd-offset", 9017)
	product, binding, node, profile := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	zeroSquad, realSquad, expiredSquad := uuid.New(), uuid.New(), uuid.New()
	zeroExpiry := time.Time{}.In(zone)
	realExpiry := now.Add(time.Hour).In(zone)
	expired := now.Add(-time.Second).In(zone)
	policy := &productaccess.Policy{
		Bindings: []productaccess.Binding{{ProductID: product, BindingID: binding, NodeID: node, ProfileID: profile, Version: 1, Active: true}},
		Assignments: []productaccess.Assignment{
			{ID: uuid.New(), ProductID: product, SquadID: zeroSquad, Version: 1, ExpiresAt: zeroExpiry},
			{ID: uuid.New(), ProductID: product, SquadID: expiredSquad, Version: 1, ExpiresAt: expired},
			{ID: uuid.New(), ProductID: product, SquadID: realSquad, Version: 1, ExpiresAt: realExpiry},
		},
	}
	encoded, err := Encode(Snapshot{Format: ProductAccessFormat, BuiltAt: now, Users: []contract.UserRecord{}, Squads: []contract.SquadRecord{}, ProductAccess: policy})
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := Decode(bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	if decoded.ProductAccess == nil || len(decoded.ProductAccess.Assignments) != len(policy.Assignments) {
		t.Fatal("product access assignments did not round-trip")
	}
	var zero, roundTripped, expiredRoundTripped time.Time
	var zeroSeen, realSeen, expiredSeen bool
	for _, assignment := range decoded.ProductAccess.Assignments {
		switch assignment.SquadID {
		case zeroSquad:
			zero = assignment.ExpiresAt
			zeroSeen = true
		case realSquad:
			roundTripped = assignment.ExpiresAt
			realSeen = true
		case expiredSquad:
			expiredRoundTripped = assignment.ExpiresAt
			expiredSeen = true
		}
	}
	if !zeroSeen || !zero.IsZero() || !realSeen || roundTripped.IsZero() || !roundTripped.Equal(realExpiry) || roundTripped.Location() != time.UTC || !expiredSeen || !expiredRoundTripped.Equal(expired) || expiredRoundTripped.Location() != time.UTC {
		t.Fatalf("expiry normalization failed: zero=%v real=%v expired=%v", zero, roundTripped, expiredRoundTripped)
	}
	if !decoded.ProductAccess.AllowedFor(uuid.New(), binding, node, profile, []uuid.UUID{zeroSquad}, []uuid.UUID{zeroSquad}, now) {
		t.Fatal("zero-expiry grant was lost")
	}
	if decoded.ProductAccess.AllowedFor(uuid.New(), binding, node, profile, []uuid.UUID{expiredSquad}, []uuid.UUID{expiredSquad}, now) {
		t.Fatal("expired grant expanded access after wire round-trip")
	}
}
