package users

import "github.com/google/uuid"

type LimitReason string

const (
	LimitExpired LimitReason = "expired"
	LimitTraffic LimitReason = "limited"
)

type LimitCandidate struct {
	ID       uuid.UUID
	Username string
	Reason   LimitReason
}
