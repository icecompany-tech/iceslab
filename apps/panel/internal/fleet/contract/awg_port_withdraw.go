package contract

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/google/uuid"
)

type portWithdrawalQuery struct {
	portCleanupQuery
	Intent string `json:"intent"`
}
type portWithdrawalReply struct {
	OK     bool   `json:"ok"`
	Digest string `json:"digest"`
}

const portWithdrawalPath = "/v1/awg/ports/withdraw"

// WithdrawPort is one idempotent attempt against the original pinned exit.
// The ACK never grants permission to free a slot. FetchPortCleanup independently
// verifies the detailed receipt and the target again at commit.
func (t *UserTransport) WithdrawPort(ctx context.Context, node, generation, installation, reservation uuid.UUID, withdrawal int64, scope, intent, leaf [32]byte) error {
	if withdrawal != 3 && withdrawal != 4 || node == uuid.Nil || generation == uuid.Nil || installation == uuid.Nil || reservation == uuid.Nil || scope == [32]byte{} || intent == [32]byte{} || leaf == [32]byte{} {
		return ErrAgentUnconfirmed
	}
	nonce, err := uuid.NewRandom()
	if err != nil {
		return ErrAgentUnconfirmed
	}
	raw, err := json.Marshal(portWithdrawalQuery{portCleanupQuery{installation, node, generation, reservation, withdrawal, hex.EncodeToString(scope[:]), nonce}, hex.EncodeToString(intent[:])})
	if err != nil {
		return ErrAgentUnconfirmed
	}
	ctx, cancel := context.WithTimeout(ctx, userAgentTimeout)
	defer cancel()
	target, err := t.leaseTarget(ctx, node)
	if err != nil {
		return err
	}
	resp, err := t.postAWG(ctx, target, portWithdrawalPath, raw, &leaf)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return ErrAgentUnconfirmed
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxUserAckBytes+1))

	expected, e := json.Marshal(portWithdrawalReply{true, fmt.Sprintf("%x", sha256.Sum256(raw))})
	if err != nil || e != nil || !bytes.Equal(body, expected) || ctx.Err() != nil {
		return ErrAgentUnconfirmed
	}
	return nil
}
