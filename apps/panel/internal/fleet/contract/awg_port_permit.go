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

type portPermitQuery struct {
	Installation uuid.UUID `json:"installation"`
	Node         uuid.UUID `json:"node"`
	Generation   uuid.UUID `json:"generation"`
	Reservation  uuid.UUID `json:"reservation"`
	Scope        string    `json:"scope"`
	Intent       string    `json:"intent"`
	Nonce        uuid.UUID `json:"nonce"`
}

type portPermitReply struct {
	Permitted bool   `json:"permitted"`
	Digest    string `json:"digest"`
}

const portPermitPath = "/v1/awg/ports/check-permit"

// CheckPortPermit confirms the installed kernel permit at one instant.
// This neither authorizes a dispatch nor verifies external reachability.
func (t *UserTransport) CheckPortPermit(ctx context.Context, node, generation, installation, reservation uuid.UUID, scope, intent, leaf [32]byte) (LeaseTargetCheck, error) {
	if node == uuid.Nil || generation == uuid.Nil || installation == uuid.Nil || reservation == uuid.Nil || scope == [32]byte{} || intent == [32]byte{} || leaf == [32]byte{} {
		return nil, ErrAgentUnconfirmed
	}
	nonce, err := uuid.NewRandom()
	if err != nil {
		return nil, ErrAgentUnconfirmed
	}
	raw, err := json.Marshal(portPermitQuery{installation, node, generation, reservation, hex.EncodeToString(scope[:]), hex.EncodeToString(intent[:]), nonce})
	if err != nil {
		return nil, ErrAgentUnconfirmed
	}
	ctx, cancel := context.WithTimeout(ctx, userAgentTimeout)
	defer cancel()
	target, err := t.leaseTarget(ctx, node)
	if err != nil {
		return nil, err
	}
	resp, err := t.postAWG(ctx, target, portPermitPath, raw, &leaf)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, ErrAgentUnconfirmed
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxUserAckBytes+1))

	expected, e := json.Marshal(portPermitReply{true, fmt.Sprintf("%x", sha256.Sum256(raw))})
	if err != nil || e != nil || !bytes.Equal(body, expected) || ctx.Err() != nil {
		return nil, ErrAgentUnconfirmed
	}
	return verifyPortTarget(node, target), nil
}
