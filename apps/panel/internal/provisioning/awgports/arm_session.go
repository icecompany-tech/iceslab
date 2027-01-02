package awgports

import (
	"crypto/sha256"
	"encoding/binary"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports/sqlcgen"
)

// The keys are coordination locks, not credentials. Take both or fail
// the transaction. The issuer and lookup service share the primary DB.
func (p Publication) armKeys(intent [32]byte) (sqlcgen.HasAWGPortArmParams, error) {
	if p.Installation == uuid.Nil || p.Request.ID == uuid.Nil || intent == ([32]byte{}) {
		return sqlcgen.HasAWGPortArmParams{}, ErrChanged
	}
	h := sha256.New()
	h.Write([]byte("iceslab.awg-port.arm.v1"))
	h.Write(p.Request.ID[:])
	h.Write(p.Installation[:])
	h.Write(intent[:])
	sum := h.Sum(nil)
	keys := sqlcgen.HasAWGPortArmParams{FirstKey: int64(binary.BigEndian.Uint64(sum)), SecondKey: int64(binary.BigEndian.Uint64(sum[8:]))}
	if keys.FirstKey == keys.SecondKey {
		return sqlcgen.HasAWGPortArmParams{}, ErrChanged
	}
	return keys, nil
}
