package membership

import (
	"bytes"
	"encoding/json"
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

// Without the layout stage, never let an agent keep unverified files referenced
// by this new drawing. Pure IP, domain and protocol rules need no upload.
func inboundNeedsGeo(request *wire.ApplyInboundsRequest) bool {
	if request.Geo != nil {
		return false
	}
	data, err := json.Marshal(request)
	return err != nil || bytes.Contains(data, []byte("\"geosite:")) ||
		bytes.Contains(data, []byte("\"geoip:")) || bytes.Contains(data, []byte("\"ext:")) ||
		bytes.Contains(data, []byte("\"ext-domain:")) || bytes.Contains(data, []byte("\"ext-ip:")) ||
		bytes.Contains(data, []byte("iceslab-")) && bytes.Contains(data, []byte(".json\""))
}
