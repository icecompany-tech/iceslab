package exitrights

import (
	"fmt"
	"time"

	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// AssessSnapshot consumes the canonical wire contract and performs no network
// probe. A stale or incomplete snapshot never returns a sellable assessment.
func AssessSnapshot(snapshot AddressSnapshot, now time.Time, maxAge time.Duration) (InventoryStatus, []AddressAssessment, error) {
	observedAt, err := validateSnapshot(snapshot)
	if err != nil {
		return InventoryUnknown, nil, err
	}
	if maxAge <= 0 {
		return InventoryUnknown, nil, fmt.Errorf("%w: maxAge must be positive", ErrInvalidSnapshot)
	}
	assessments := assessAddresses(snapshot)
	if now.Before(observedAt) || now.Sub(observedAt) > maxAge {
		for i := range assessments {
			if assessments[i].State == AddressConfirmed {
				assessments[i].State = AddressUnverified
				assessments[i].Reason = "snapshot is stale"
			}
		}
		return InventoryStale, assessments, nil
	}
	for _, item := range assessments {
		if item.State == AddressConfirmed {
			return InventoryReady, assessments, nil
		}
	}
	// An empty, valid snapshot is evidence of no currently saleable address,
	// not proof that the agent lacks the inventory capability.
	return InventoryUnknown, assessments, nil
}

func assessAddresses(snapshot AddressSnapshot) []AddressAssessment {
	out := make([]AddressAssessment, 0, len(snapshot.Addresses))
	publicOwners := make(map[string][]int)
	for _, address := range snapshot.Addresses {
		assessment := wire.AssessAddress(address, "")
		item := AddressAssessment{
			ID: address.ID, Interface: address.Interface, LocalIP: address.LocalIP,
			PublicIP: assessment.PublicIP, State: AddressState(assessment.State), Reason: assessment.Reason,
		}
		if item.State == AddressConfirmed {
			publicOwners[item.PublicIP] = append(publicOwners[item.PublicIP], len(out))
		}
		out = append(out, item)
	}
	for publicIP, indexes := range publicOwners {
		if len(indexes) < 2 {
			continue
		}
		for _, index := range indexes {
			out[index].PublicIP = publicIP
			out[index].State = AddressConflict
			out[index].Reason = "the public IP is shared by multiple local sources"
		}
	}
	return out
}
