package contract

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess/personal_source"
)

// PersonalSourceIdentity obtains the current Xray UUID in the caller's snapshot.
func PersonalSourceIdentity(ctx context.Context, tx personalsource.Tx, userID uuid.UUID, now time.Time) (uuid.UUID, error) {
	if tx == nil || userID == uuid.Nil || now.IsZero() {
		return uuid.Nil, ErrPersonalSourceDenied
	}
	id, found, err := personalsource.ReadIdentity(ctx, tx, userID, now)
	if err != nil {
		return uuid.Nil, errors.New("read personal source identity failed")
	}
	if !found || id == uuid.Nil {
		return uuid.Nil, ErrPersonalSourceDenied
	}
	return id, nil
}
