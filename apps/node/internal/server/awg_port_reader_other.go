//go:build !linux

package server

import (
	"errors"
	"github.com/google/uuid"
)

type portLocalAuthority struct{}

func newPortCleanupReader(*Config, string, uuid.UUID, uuid.UUID, string) (PortCleanupReader, PortPermitReader, PortWithdrawer, error) {
	return nil, nil, nil, errors.New("AWG port receipts require Linux")
}
