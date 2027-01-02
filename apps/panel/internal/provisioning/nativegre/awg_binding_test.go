package nativegre

import (
	"errors"
	"testing"

	"github.com/google/uuid"
)

func TestAWGBindingGrantVersion(t *testing.T) {
	base := AWGBinding{
		Revision:         "1",
		OwnerID:          uuid.UUID{15: 1},
		DeviceID:         uuid.UUID{15: 2},
		ProfileID:        uuid.UUID{15: 3},
		BindingID:        uuid.UUID{15: 4},
		DeviceRevision:   1,
		DeliveryRevision: 2,
		GrantVersion:     7, PairVersion: 3,
		ProductID:    uuid.UUID{15: 5},
		LeaseID:      uuid.UUID{15: 6},
		LeaseVersion: 8,
	}
	if !base.valid("1") {
		t.Fatal("valid AWG binding was rejected")
	}

	for _, version := range []int64{0, -1} {
		bad := base
		bad.GrantVersion = version
		if bad.valid("1") {
			t.Fatalf("grant version %d accepted", version)
		}
	}

	for _, v := range []int64{-1, 0, 2, 4} {
		bad := base
		bad.PairVersion = v
		if (v <= 0 && bad.valid(base.Revision)) || sameAWGBinding(base, bad) {
			t.Fatal("pair version was not fenced")
		}
	}
	if !sameAWGBinding(base, base) {
		t.Fatal("identical AWG binding did not compare equal")
	}
	for _, version := range []int64{6, 8} {
		other := base
		other.GrantVersion = version
		if sameAWGBinding(base, other) {
			t.Fatalf("grant version %d was accepted as a replay", version)
		}
	}
}

func TestAWGBindingStaleProofIsSweepMarker(t *testing.T) {
	err := errors.Join(ErrStaleRevision, errAWGBindingStale)
	if !errors.Is(err, ErrStaleRevision) || !errors.Is(err, errAWGBindingStale) {
		t.Fatal("stale AWG proof did not retain both failure markers")
	}
	if errors.Is(ErrStaleRevision, errAWGBindingStale) {
		t.Fatal("generic stale journal was classified as a stale AWG proof")
	}
}
