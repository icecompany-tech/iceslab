package cascades

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

// GREAgentTransport sends a phase to the endpoint registered for the given
// node. Implementations must authenticate the endpoint before accepting an ACK.
type GREAgentTransport interface {
	SendGRECommand(context.Context, uuid.UUID, wire.GRECommand, time.Time) (wire.GREACK, error)
}

// DispatchGRE sends a previously admitted command and commits the ACK. An
// activation refusal immediately persists a removal for both peers. Pending
// removal commands can be resumed after a worker or panel restart.
func (w *Writer) DispatchGRE(ctx context.Context, transport GREAgentTransport, dispatch GREDispatch) (GREProgress, error) {
	if transport == nil {
		return GREProgress{}, ErrInvalidWrite
	}
	node := dispatch.NodeID
	ack, err := transport.SendGRECommand(ctx, node, dispatch.GRECommand, dispatch.Deadline)
	if err == nil {
		progress, acceptErr := w.AcceptGREACK(ctx, node, ack, time.Now().UTC())
		if acceptErr == nil || errors.Is(acceptErr, ErrGREMaterialChanged) || dispatch.Command != wire.GREActivate {
			return progress, acceptErr
		}
		err = acceptErr
	}
	if dispatch.Command != wire.GREActivate {
		return GREProgress{}, fmt.Errorf("send GRE command: %w", err)
	}

	// The send deadline may already have elapsed. Persist the withdrawal
	// with a short independent deadline so cleanup survives the timeout.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	progress, abortErr := w.abortDispatchedGRE(cleanup, dispatch, time.Now().UTC())
	if abortErr != nil {
		return GREProgress{}, errors.Join(err, abortErr)
	}
	return progress, fmt.Errorf("activate GRE end: %w", err)
}
