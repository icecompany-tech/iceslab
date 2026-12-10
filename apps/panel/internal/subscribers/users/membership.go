package users

import (
	bytecmp "bytes"
	"errors"
	"slices"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

var (
	ErrMembershipUserNotFound  = errors.New("membership user not found")
	ErrMembershipSquadNotFound = errors.New("membership squad not found")
	ErrMembershipDuplicate     = errors.New("duplicate membership squad")
	ErrMembershipQueueMissing  = errors.New("membership queue unavailable")
)

const allMembershipSquad = contract.AllSquadID

func normaliseMembership(squadIDs []uuid.UUID) ([]uuid.UUID, error) {
	if len(squadIDs) == 0 {
		return []uuid.UUID{uuid.MustParse(allMembershipSquad)}, nil
	}
	ids := slices.Clone(squadIDs)
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return bytecmp.Compare(a[:], b[:]) })
	for i := 1; i < len(ids); i++ {
		if ids[i] == ids[i-1] {
			return nil, ErrMembershipDuplicate
		}
	}
	return ids, nil
}

// Preserve the error chain for trusted callers without exposing a producer
// error or database connection details in the operator-facing message.
type membershipWriteError struct{ cause error }

func (e membershipWriteError) Error() string { return "replace membership failed" }
func (e membershipWriteError) Unwrap() error { return e.cause }
