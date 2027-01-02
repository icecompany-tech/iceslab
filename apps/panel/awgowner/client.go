// Package awgowner connects a trusted bot adapter to a dedicated AWG owner
// endpoint. It never contacts Telegram. The caller must authenticate updates
// and resolve the account before both Prepare and Confirm.
package awgowner

import (
	"errors"
	"github.com/google/uuid"
)

var (
	// ErrOutcomeUnknown means the server may already have changed the device.
	// Reconcile the saved operation before asking for another confirmation.
	ErrOutcomeUnknown = errors.New("unknown AWG mutation outcome")
	ErrInvalid        = errors.New("invalid AWG owner input")
	ErrUnavailable    = errors.New("AWG owner request outcome unavailable")
	ErrRejected       = errors.New("AWG owner request rejected")
	ErrConflict       = errors.New("AWG owner state changed or operation refused")
	ErrResponse       = errors.New("invalid AWG owner response")
	ErrApproval       = errors.New("AWG approval missing, expired or unrelated")
	ErrBusy           = errors.New("AWG approval already pending or capacity reached")
)

// Config selects one fixed endpoint. Neither the address nor the target
// is taken from callback data. ServerSHA256 pins the server leaf DER.
type Config struct {
	Address, CertFile, KeyFile, ServerCAFile string
	ServerSHA256                             [32]byte
	BindingID                                uuid.UUID
	Generation3                              bool
}

// Account is supplied by the trusted identity resolver. Never accept
// OwnerID or TelegramID from user text, button data or a forwarded message.
type Account struct {
	OwnerID    uuid.UUID
	TelegramID int64
}

// Device contains only public material. Persist the same ID and public key
// across an ambiguous outcome. Revision is zero for a new reservation.
type Device struct {
	ID        uuid.UUID
	PublicKey string
	PSKSHA256 string
	Revision  int64
}

type Action string

const (
	Reserve Action = "reserve"
	Issue   Action = "issue"
	Revoke  Action = "revoke"
)
