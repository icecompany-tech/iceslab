package exitrights

import (
	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights/sqlcgen"
)

const sharedXrayPoolNamespace = "iceslab/shared/xray/v1"

// SharedProof is the read-only proof that a shared-pool reservation currently
// identifies one confirmed source on one node. It grants no ticket and does
// not publish or mutate a route.
type SharedProof struct {
	Source   PersonalSource
	SquadID  uuid.UUID
	Revision int64
}

// SharedXrayPoolID returns the only pool identity accepted for a shared Xray
// product. Callers must not supply an arbitrary pool identifier.
func SharedXrayPoolID(productID uuid.UUID) string {
	return uuid.NewSHA1(productID, []byte(sharedXrayPoolNamespace)).String()
}

func findSharedAssignment(rows []sqlcgen.PanelSharedExitAssignment, poolID string, userID, productID uuid.UUID) (sqlcgen.PanelSharedExitAssignment, error) {
	user := userID.String()
	product := productID.String()
	var found sqlcgen.PanelSharedExitAssignment
	foundOne := false
	seenUsers := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		if row.PoolID != poolID || row.UserID == "" || row.CandidateID == "" {
			return sqlcgen.PanelSharedExitAssignment{}, ErrConflict
		}
		if _, duplicate := seenUsers[row.UserID]; duplicate {
			return sqlcgen.PanelSharedExitAssignment{}, ErrConflict
		}
		seenUsers[row.UserID] = struct{}{}
		if row.UserID != user {
			continue
		}
		if foundOne || row.Product != product {
			return sqlcgen.PanelSharedExitAssignment{}, ErrNoAccess
		}
		found = row
		foundOne = true
	}
	if !foundOne {
		return sqlcgen.PanelSharedExitAssignment{}, ErrNoAccess
	}
	return found, nil
}

func findSharedCandidateRow(rows []sqlcgen.ListSharedCandidatesRow, poolID, candidateID string, nodeID uuid.UUID) (sqlcgen.ListSharedCandidatesRow, error) {
	var found sqlcgen.ListSharedCandidatesRow
	foundOne := false
	seenIDs := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		if row.PoolID != poolID || row.CandidateID == "" || row.NodeID == "" {
			return sqlcgen.ListSharedCandidatesRow{}, ErrConflict
		}
		if _, duplicate := seenIDs[row.CandidateID]; duplicate {
			return sqlcgen.ListSharedCandidatesRow{}, ErrConflict
		}
		seenIDs[row.CandidateID] = struct{}{}
		if row.CandidateID != candidateID {
			continue
		}
		if foundOne || row.NodeID != nodeID.String() {
			return sqlcgen.ListSharedCandidatesRow{}, ErrNoAccess
		}
		found = row
		foundOne = true
	}
	if !foundOne {
		return sqlcgen.ListSharedCandidatesRow{}, ErrNoAccess
	}
	return found, nil
}
