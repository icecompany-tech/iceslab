package coreinstall

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodematerial"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/nodematerial/sqlcgen"
)

// InstallationDispatcher is the narrow transport port used after a queued
// installation has committed. Keeping dispatch outside the transaction avoids
// holding database locks across network I/O.
type InstallationDispatcher interface {
	SubmitCoreInstallation(context.Context, uuid.UUID, uuid.UUID, fleet.SubmitCoreInstallationInput) (fleet.CoreInstallation, error)
}

// DispatchBinary signs the persisted ticket with the panel client identity and
// sends it to the agent. The private key is loaded only for this call and is
// never persisted or included in an error. Callers should invoke this only
// after CreateBinary has committed; a failed dispatch is reconciled by the
// scheduler using the still-queued row.
func DispatchBinary(ctx context.Context, db sqlcgen.DBTX, dispatcher InstallationDispatcher, result BinaryCreateResult) (fleet.CoreInstallation, error) {
	if db == nil || dispatcher == nil || result.ID == uuid.Nil || result.NodeID == uuid.Nil || result.Ticket == "" {
		return fleet.CoreInstallation{}, errors.New("incomplete core installation dispatch")
	}
	identity, err := nodematerial.ReadPanelClient(ctx, db)
	if err != nil {
		return fleet.CoreInstallation{}, fmt.Errorf("read panel client identity: %w", err)
	}
	signed, err := SignTicket(result.Ticket, identity)
	if err != nil {
		return fleet.CoreInstallation{}, err
	}
	out, err := dispatcher.SubmitCoreInstallation(ctx, result.NodeID, result.ID, fleet.SubmitCoreInstallationInput{
		Ticket: signed.Ticket, Certificate: signed.Certificate, Signature: signed.Signature,
	})
	if err != nil {
		return fleet.CoreInstallation{}, fmt.Errorf("submit core installation: %w", err)
	}
	return out, nil
}
