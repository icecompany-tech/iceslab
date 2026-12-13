package contract

import (
	"errors"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/render"
)

// MissingNodeChainSecret limits on-demand initialization to the delivery target.
func MissingNodeChainSecret(err error, node uuid.UUID) bool {
	var missing *render.MaterialMissing
	return errors.As(err, &missing) && missing.Node == node && missing.Material == "chain_secret"
}
