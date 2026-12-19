package membership

import (
	"slices"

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
			user.InboundIDs = &ids
			user.Credentials.AmneziaWGPublicKey = ""
			user.Credentials.AmneziaWGAllowedIP = ""
			user.Credentials.AmneziaWGAllowedIP3 = ""
		}
		batch[i] = user
	}
	return batch
}
