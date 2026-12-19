package users

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

// EndpointUser reads the active row and grants for the operator's request in
// the caller's transaction. The token is needed only to print AWG download URLs.
func (r *Reader) EndpointUser(ctx context.Context, id uuid.UUID) (contract.UserRecord, string, bool, error) {
	rows, err := r.q.LiveUsers(ctx, &id)
	if err != nil {
		return contract.UserRecord{}, "", false, fmt.Errorf("endpoint subscriber: %w", err)
	}
	if len(rows) == 0 {
		return contract.UserRecord{}, "", false, nil
	}
	users, err := r.snapshotRecords(ctx, rows, &id)
	if err != nil {
		return contract.UserRecord{}, "", false, err
	}
	return users[0], rows[0].SubscriptionToken, true, nil
}
