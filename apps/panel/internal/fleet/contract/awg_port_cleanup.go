package contract

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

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

// FetchPortCleanup asks only for a fresh readback. Never resend an install
// or a revoke after losing a receipt.
func (t *UserTransport) FetchPortCleanup(ctx context.Context, node, generation, installation, reservation uuid.UUID, withdrawal int64, scope, leaf [32]byte) (PortCleanupProof, LeaseTargetCheck, error) {
	var none PortCleanupProof
	if node == uuid.Nil || generation == uuid.Nil || installation == uuid.Nil || reservation == uuid.Nil || (withdrawal != 3 && withdrawal != 4) || scope == [32]byte{} || leaf == [32]byte{} {
		return none, nil, ErrAgentUnconfirmed
	}
	nonce, err := uuid.NewRandom()
	if err != nil {
		return none, nil, ErrAgentUnconfirmed
	}
	raw, err := json.Marshal(portCleanupQuery{installation, node, generation, reservation, withdrawal, hex.EncodeToString(scope[:]), nonce})
	if err != nil {
		return none, nil, ErrAgentUnconfirmed
	}
	ctx, cancel := context.WithTimeout(ctx, userAgentTimeout)
	defer cancel()
	target, err := t.leaseTarget(ctx, node)
	if err != nil {
		return none, nil, err
	}
	resp, err := t.postAWG(ctx, target, portCleanupPath, raw, &leaf)
	if err != nil {
		return none, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusConflict && withdrawal == 3 && resp.Header.Get("Content-Type") == "application/json" {
		data, e := io.ReadAll(io.LimitReader(resp.Body, 513))
		var hint portPreparedReply
		if e == nil && len(data) <= 512 && json.Unmarshal(data, &hint) == nil && ctx.Err() == nil {
			val, e := hex.DecodeString(hint.Prepared)
			want, _ := json.Marshal(portPreparedReply{fmt.Sprintf("%x", sha256.Sum256(raw)), hex.EncodeToString(val)})
			if e == nil && len(val) == 32 && [32]byte(val) != [32]byte{} && bytes.Equal(want, data) {
				return PortCleanupProof{Intent: [32]byte(val)}, verifyPortTarget(node, target), ErrPortPrepared
			}
		}
	}
	if resp.StatusCode != http.StatusOK {
		return none, nil, ErrAgentUnconfirmed
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxUserAckBytes+1))
	var reply portCleanupReply
	if err != nil || len(body) > maxUserAckBytes || ctx.Err() != nil || json.Unmarshal(body, &reply) != nil || !reply.OK ||
		reply.Attempt == uuid.Nil || reply.Digest != fmt.Sprintf("%x", sha256.Sum256(raw)) {
		return none, nil, ErrAgentUnconfirmed
	}
	canonical, err := json.Marshal(reply)
	intent, e := hex.DecodeString(reply.Intent)
	if err != nil || !bytes.Equal(body, canonical) || e != nil || len(intent) != 32 || [32]byte(intent) == [32]byte{} || hex.EncodeToString(intent) != reply.Intent {
		return none, nil, ErrAgentUnconfirmed
	}
	sum := sha256.Sum256(append(intent, reply.Attempt[:]...))
	if reply.Record != hex.EncodeToString(sum[:]) {
		return none, nil, ErrAgentUnconfirmed
	}
	return PortCleanupProof{[32]byte(intent), sum, reply.Attempt}, verifyPortTarget(node, target), nil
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
