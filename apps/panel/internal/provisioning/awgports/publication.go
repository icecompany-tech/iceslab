package awgports

import (
	"encoding/hex"

	"github.com/google/uuid"
)

// Publication fixes the exact authorization, route and exit process before
// dispatch. The installation is unique to this reservation attempt.
type Publication struct {
	Request                  Request
	Proof                    Proof
	Installation, Generation uuid.UUID
	RouteDigest              string
}

func (p Publication) saved() ([]byte, error) {
	digest, err := hex.DecodeString(p.RouteDigest)
	if err != nil || len(digest) != 32 || [32]byte(digest) == [32]byte{} || hex.EncodeToString(digest) != p.RouteDigest ||
		!p.Request.Valid() || p.Installation == uuid.Nil || p.Generation == uuid.Nil || p.Proof.ExitNodeID == uuid.Nil {
		return nil, ErrChanged
	}
	params, err := reservationParams(p.Request, p.Proof)
	if err != nil {
		return nil, err
	}
	return params.Proof, nil
}

// CleanupReceipt is a trusted transport result after confirmed removal and
// flow drain. Never construct it from operator input or a local timeout.
type CleanupReceipt struct {
	Reservation, Exit, Generation, Installation, Attempt uuid.UUID
	Withdrawal                                           int64
	Intent, RecordSHA256                                 [32]byte
}
