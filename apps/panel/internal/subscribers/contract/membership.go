package contract

import "github.com/google/uuid"

// MembershipLockName is the shared advisory-lock name for a user's membership.
func MembershipLockName(userID uuid.UUID) string {
	return "iceslab.membership:" + userID.String()
}
