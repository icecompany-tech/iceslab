package awgports

import (
	"github.com/google/uuid"
)

// CleanupTarget identifies one durable withdrawal. It carries no authority
// to release a port or to choose an endpoint.
type CleanupTarget struct {
	DeviceID, ReservationID uuid.UUID
	Revision                int64
}
