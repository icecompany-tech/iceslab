package contract

import (
	"context"
	"errors"

	"github.com/google/uuid"
)

type portCleanupQuery struct {
	Installation uuid.UUID `json:"installation"`
	Node         uuid.UUID `json:"node"`
	Generation   uuid.UUID `json:"generation"`
	Reservation  uuid.UUID `json:"reservation"`
	Withdrawal   int64     `json:"withdrawal"`
	Scope        string    `json:"scope"`
	Nonce        uuid.UUID `json:"nonce"`
}

type portCleanupReply struct {
	OK      bool      `json:"ok"`
	Digest  string    `json:"digest"`
	Intent  string    `json:"intent"`
	Attempt uuid.UUID `json:"attempt"`
	Record  string    `json:"record"`
}

const portCleanupPath = "/v1/awg/ports/cleanup-receipt"

type portPreparedReply struct {
	Digest   string `json:"digest"`
	Prepared string `json:"prepared"`
}

var ErrPortPrepared = errors.New("port preparation still pending")

type PortCleanupProof struct {
	Intent, Record [32]byte
	Attempt        uuid.UUID
}

func verifyPortTarget(node uuid.UUID, target *inboundAgentTarget) LeaseTargetCheck {
	return func(ctx context.Context, nodes *Nodes) error {
		if got, e := nodes.store.queries.LockPortCleanupTarget(ctx, node); e != nil || got != node {
			return ErrAgentUnconfirmed
		}
		current, err := nodes.transportTarget(ctx, node, nil)
		if err != nil || *current != *target {
			return ErrAgentUnconfirmed
		}
		return nil
	}
}
