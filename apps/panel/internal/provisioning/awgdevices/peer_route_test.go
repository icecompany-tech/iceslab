package awgdevices_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
)

func TestResolveConfirmedPeerInvalidReference(t *testing.T) {
	resolve := awgdevices.ResolveConfirmedPeer
	valid := awgdevices.PeerRef{
		Identity:       awgdevices.Identity{DeviceID: uuid.UUID{1}, OwnerID: uuid.UUID{2}, ProfileID: uuid.UUID{3}},
		Target:         awgdevices.Target{NodeID: uuid.UUID{4}, BindingID: uuid.UUID{5}},
		DeviceRevision: 1, DeliveryRevision: 1,
	}
	for _, tc := range []struct {
		name   string
		change func(*awgdevices.PeerRef)
	}{
		{"missing device ID", func(r *awgdevices.PeerRef) { r.DeviceID = uuid.Nil }},
		{"missing owner ID", func(r *awgdevices.PeerRef) { r.OwnerID = uuid.Nil }},
		{"missing profile ID", func(r *awgdevices.PeerRef) { r.ProfileID = uuid.Nil }},
		{"missing node ID", func(r *awgdevices.PeerRef) { r.NodeID = uuid.Nil }},
		{"missing binding ID", func(r *awgdevices.PeerRef) { r.BindingID = uuid.Nil }},
		{"missing device revision", func(r *awgdevices.PeerRef) { r.DeviceRevision = 0 }},
		{"negative delivery revision", func(r *awgdevices.PeerRef) { r.DeliveryRevision = -1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref := valid
			tc.change(&ref)
			// The embedded nil transaction panics on any attempted database call.
			ip, err := resolve(t.Context(), unusedPeerRouteTx{}, ref)
			if ip.IsValid() || !errors.Is(err, awgdevices.ErrInvalid) {
				t.Fatalf("invalid peer reference: got address=%v, err=%v", ip.IsValid(), err)
			}
		})
	}
	if ip, err := resolve(t.Context(), nil, valid); ip.IsValid() || !errors.Is(err, awgdevices.ErrInvalid) {
		t.Fatalf("missing transaction: got address=%v, err=%v", ip.IsValid(), err)
	}
}

type unusedPeerRouteTx struct{ pgx.Tx }
