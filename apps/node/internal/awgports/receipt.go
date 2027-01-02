package awgports

import (
	"crypto/sha256"
	"fmt"

	"github.com/google/uuid"
)

// CleanupEvidence is local to the agent. Never send addresses, lease
// identities or journal contents to the HTTP client.
type CleanupEvidence struct {
	Installation, Node, Generation, Reservation, Attempt uuid.UUID
	Scope, Intent, Record                                [32]byte
}

func (e CleanupEvidence) Valid() bool {
	return e.Installation != uuid.Nil && e.Node != uuid.Nil && e.Generation != uuid.Nil && e.Reservation != uuid.Nil && e.Attempt != uuid.Nil &&
		e.Scope != [32]byte{} && e.Intent != [32]byte{} && e.Record == sha256.Sum256(append(e.Intent[:], e.Attempt[:]...))
}

// MappingDigest must agree with the independent panel projection.
func MappingDigest(id uuid.UUID, version int64, device, lease uuid.UUID, leaseVersion int64, local, peer, transport string, first, last, peerFirst uint16, link, attempt uuid.UUID, revision uint64, plan [32]byte, until int64) [32]byte {
	return sha256.Sum256([]byte(fmt.Sprintf("iceslab-port-v1|%s|%d|%s|%s|%d|%s|%s|%s|%d|%d|%d|%s|%s|%d|%x|%d",
		id, version, device, lease, leaseVersion, local, peer, transport, first, last, peerFirst, link, attempt, revision, plan, until)))
}
