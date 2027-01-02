package orphan

import (
	"errors"

	"github.com/google/uuid"
)

const MaxCutoverSubscribers = 100

type CutoverResult struct {
	Queued        int `json:"queued"`
	AlreadyQueued int `json:"alreadyQueued"`
	Skipped       int `json:"skipped"`
}

func validateCutover(cutoverID uuid.UUID, userIDs []uuid.UUID) error {
	if cutoverID == uuid.Nil || len(userIDs) == 0 || len(userIDs) > MaxCutoverSubscribers {
		return errors.New("invalid cutover reconciliation batch")
	}
	seen := make(map[uuid.UUID]struct{}, len(userIDs))
	for _, id := range userIDs {
		if _, duplicate := seen[id]; id == uuid.Nil || duplicate {
			return errors.New("invalid or duplicate cutover subscriber UUID")
		}
		seen[id] = struct{}{}
	}
	return nil
}
