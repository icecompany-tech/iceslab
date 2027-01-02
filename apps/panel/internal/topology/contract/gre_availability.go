package contract

import (
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/cascades"
)

// GREApplyAvailable derives the panel's admission bit from agent facts.
func GREApplyAvailable(f fleet.CascadeCapability) bool {
	return cascades.GREProductionAdmitted && cascades.NodeCanApplyGRE(f)
}

// GREApplyAdmitted is the production rollout gate for every renderer and
// delivery path. Keeping this behind topology/contract prevents stored GRE
// rows from becoming usable before the release is admitted.
func GREApplyAdmitted() bool { return cascades.GREProductionAdmitted }
