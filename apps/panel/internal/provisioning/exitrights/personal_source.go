package exitrights

import (
	"net/netip"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract/addressinventory"
)

// PersonalSource is the only source material a future personal-route writer
// may use. It contains the private bind address for NAT and the independently
// confirmed public address used by the active lease proof.
type PersonalSource struct {
	AddressID string
	LocalIP   string
	PublicIP  string
	ExpiresAt time.Time
}

func resolvePersonalSnapshot(snapshot AddressSnapshot, candidateID, expectedPublicIP string, nodeID uuid.UUID, now time.Time, expiresAt time.Time) (PersonalSource, error) {
	if snapshot.NodeID != nodeID.String() {
		return PersonalSource{}, ErrNoAccess
	}
	status, assessments, err := AssessSnapshot(snapshot, now, addressinventory.MaxAge)
	if err != nil {
		return PersonalSource{}, err
	}
	if status != InventoryReady {
		return PersonalSource{}, ErrUnconfirmed
	}
	localSeen := make(map[string]struct{}, len(snapshot.Addresses))
	publicSeen := make(map[string]struct{}, len(snapshot.Addresses))
	found := -1
	for i, address := range snapshot.Addresses {
		local, parseErr := netip.ParseAddr(address.LocalIP)
		if parseErr != nil || local.Is4In6() {
			return PersonalSource{}, ErrInvalidSnapshot
		}
		if _, exists := localSeen[local.String()]; exists {
			return PersonalSource{}, ErrConflict
		}
		localSeen[local.String()] = struct{}{}
		assessment := assessments[i]
		if assessment.PublicIP != "" {
			if _, exists := publicSeen[assessment.PublicIP]; exists {
				return PersonalSource{}, ErrConflict
			}
			publicSeen[assessment.PublicIP] = struct{}{}
		}
		if address.ID != candidateID {
			continue
		}
		if found >= 0 {
			return PersonalSource{}, ErrConflict
		}
		found = i
		if !local.Is4() || assessment.State != AddressConfirmed || assessment.PublicIP != expectedPublicIP {
			return PersonalSource{}, ErrIPMismatch
		}
	}
	if found < 0 {
		return PersonalSource{}, ErrNoAccess
	}
	return PersonalSource{AddressID: candidateID, LocalIP: snapshot.Addresses[found].LocalIP, PublicIP: expectedPublicIP, ExpiresAt: expiresAt}, nil
}
