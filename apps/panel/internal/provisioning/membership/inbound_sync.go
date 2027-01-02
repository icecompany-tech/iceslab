package membership

import (
	"errors"
	"slices"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	subscribers "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func inboundRosterBatch(entries []subscribers.InboundRosterEntry, receipt *fleet.InboundReceipt) []wire.AddUserRequest {
	batch := make([]wire.AddUserRequest, len(entries))
	for i, entry := range entries {
		user := entry.Request
		if receipt != nil {
			ids := make([]string, 0, len(*user.InboundIDs))
			for _, id := range *user.InboundIDs {
				if slices.Contains(receipt.InboundIDs, id) {
					ids = append(ids, id)
				}
			}
			// The ordinary grant includes the public key in its revision digest
			// even for Xray-only users. Keep it only if this user's entire
			// nonempty scope survived and there was no WireGuard address.
			if len(ids) == 0 || !slices.Equal(ids, *user.InboundIDs) ||
				user.Credentials.AmneziaWGAllowedIP != "" || user.Credentials.AmneziaWGAllowedIP3 != "" {
				user.Credentials.AmneziaWGPublicKey = ""
			}
			user.InboundIDs = &ids
			user.Credentials.AmneziaWGAllowedIP = ""
			user.Credentials.AmneziaWGAllowedIP3 = ""
		}
		batch[i] = user
	}
	return batch
}

// The old batch supplies only the refused identities. A deleted or disabled
// user is absent from the new roster and must receive an explicit removal.
func reconcileRosterRows(users []uuid.UUID, fresh []subscribers.InboundRosterEntry, send func(uuid.UUID, *wire.AddUserRequest) error) error {
	if len(users) == 0 {
		return errors.New("missing refused roster identities")
	}
	entries := make(map[string]*subscribers.InboundRosterEntry, len(users))
	for _, user := range users {
		entries[user.String()] = nil
	}
	for i := range fresh {
		id := fresh[i].Request.UserID
		if previous, wanted := entries[id]; wanted {
			if previous != nil || fresh[i].Request.InboundIDs == nil {
				return errors.New("invalid fresh inbound roster scope")
			}
			entries[id] = &fresh[i]
		}
	}
	pending := false
	for _, user := range users {
		var add *wire.AddUserRequest
		if entry := entries[user.String()]; entry != nil {
			pending = pending || entry.PendingAWG
			if len(*entry.Request.InboundIDs) != 0 {
				add = &entry.Request
			}
		}
		if err := send(user, add); err != nil {
			return err
		}
	}
	if pending {
		return errors.New("reconciled roster has pending WireGuard addresses")
	}
	return nil
}
