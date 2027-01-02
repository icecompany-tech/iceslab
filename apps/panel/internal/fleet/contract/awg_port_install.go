package contract

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"time"

	"github.com/google/uuid"
)

type PortInstallCommand struct {
	Node         uuid.UUID  `json:"node"`
	Generation   uuid.UUID  `json:"generation"`
	Installation uuid.UUID  `json:"installation"`
	Reservation  uuid.UUID  `json:"reservation"`
	Version      int64      `json:"version"`
	Device       uuid.UUID  `json:"device"`
	Lease        uuid.UUID  `json:"lease"`
	LeaseVersion int64      `json:"leaseVersion"`
	Local        netip.Addr `json:"local"`
	Peer         netip.Addr `json:"peer"`
	Transport    string     `json:"transport"`
	First        uint16     `json:"first"`
	Last         uint16     `json:"last"`
	PeerFirst    uint16     `json:"peerFirst"`
	Link         uuid.UUID  `json:"link"`
	Attempt      uuid.UUID  `json:"attempt"`
	Revision     uint64     `json:"revision"`
	Plan         string     `json:"plan"`
	Until        int64      `json:"until"`
	Scope        string     `json:"scope"`
	Intent       string     `json:"intent,omitempty"`
	ArmBeforeMS  int64      `json:"armBeforeMs,omitempty"`
	CommitOf     uuid.UUID  `json:"commitOf,omitzero"`
	OpenOf       uuid.UUID  `json:"openOf,omitzero"`
	Nonce        uuid.UUID  `json:"nonce"`
}

type portInstallReply struct {
	OK     bool   `json:"ok"`
	Digest string `json:"digest"`
	Intent string `json:"intent"`
}

// Use a fresh, pinned HTTP/1 connection and an independent nonce for each
// phase. No alternate route, redirection or resubmission on uncertainty.
func (t *UserTransport) InstallPort(ctx context.Context, q PortInstallCommand, leaf [32]byte) ([32]byte, LeaseTargetCheck, error) {
	nonce, e := uuid.NewRandom()
	if e != nil {
		return [32]byte{}, nil, ErrAgentUnconfirmed
	}
	return t.installPort(ctx, q, leaf, nonce)
}

// StagePort returns a nonce for a closed ARM or a closed COMMIT. The caller
// must commit its database transaction before forwarding either nonce.
func (t *UserTransport) StagePort(ctx context.Context, q PortInstallCommand, leaf [32]byte) (uuid.UUID, LeaseTargetCheck, error) {
	nonce, e := uuid.NewRandom()
	if e != nil || q.Intent == "" || q.OpenOf != uuid.Nil || q.ArmBeforeMS == 0 {
		return uuid.Nil, nil, ErrAgentUnconfirmed
	}
	_, verify, e := t.installPort(ctx, q, leaf, nonce)
	if e != nil || verify == nil {
		return uuid.Nil, nil, ErrAgentUnconfirmed
	}
	return nonce, verify, nil
}

func (t *UserTransport) installPort(ctx context.Context, q PortInstallCommand, leaf [32]byte, nonce uuid.UUID) ([32]byte, LeaseTargetCheck, error) {
	var empty [32]byte
	if q.OpenOf != uuid.Nil && (q.CommitOf == uuid.Nil || q.OpenOf == q.CommitOf || nonce == q.OpenOf) {
		return empty, nil, ErrAgentUnconfirmed
	}
	if nonce == uuid.Nil || nonce == q.CommitOf || q.CommitOf != uuid.Nil && (q.Intent == "" || q.ArmBeforeMS == 0) || q.Version != 2 || q.Node == uuid.Nil || q.Generation == uuid.Nil || q.Installation == uuid.Nil || q.Reservation == uuid.Nil || leaf == empty || q.Until <= time.Now().Unix() {
		return empty, nil, ErrAgentUnconfirmed
	}
	path := "/v1/awg/ports/prepare"
	if q.Intent != "" {
		path = "/v2/awg/ports/arm"
		if q.CommitOf != uuid.Nil {
			path = "/v3/awg/ports/commit"
			if q.OpenOf != uuid.Nil {
				path = "/v3/awg/ports/open"
			}
		}
		if q.ArmBeforeMS == 0 {
			q.ArmBeforeMS = min(time.Now().Add(time.Second).UnixMilli(), time.Unix(q.Until, 0).UnixMilli())
		}
		if q.ArmBeforeMS <= time.Now().UnixMilli() {
			return empty, nil, ErrAgentUnconfirmed
		}
	}
	q.Nonce = nonce
	raw, e := json.Marshal(q)
	if e != nil {
		return empty, nil, ErrAgentUnconfirmed
	}
	ctx, cancel := context.WithTimeout(ctx, userAgentTimeout)
	defer cancel()
	target, e := t.leaseTarget(ctx, q.Node)
	if e != nil {
		return empty, nil, e
	}
	res, e := t.postAWG(ctx, target, path, raw, &leaf)
	if e != nil {
		return empty, nil, e
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "application/json" {
		return empty, nil, ErrAgentUnconfirmed
	}
	data, e := io.ReadAll(io.LimitReader(res.Body, 513))
	var reply portInstallReply
	if e != nil || len(data) > 512 || json.Unmarshal(data, &reply) != nil {
		return empty, nil, ErrAgentUnconfirmed
	}
	hash, e := hex.DecodeString(reply.Intent)
	if e != nil || len(hash) != 32 || [32]byte(hash) == empty || q.Intent != "" && q.Intent != reply.Intent {
		return empty, nil, ErrAgentUnconfirmed
	}
	want, _ := json.Marshal(portInstallReply{true, fmt.Sprintf("%x", sha256.Sum256(raw)), hex.EncodeToString(hash)})
	if !bytes.Equal(want, data) || ctx.Err() != nil || q.Until <= time.Now().Unix() {
		return empty, nil, ErrAgentUnconfirmed
	}
	return [32]byte(hash), verifyPortTarget(q.Node, target), nil
}
