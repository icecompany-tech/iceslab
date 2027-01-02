package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/awgports"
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

type preparedReader func(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, [32]byte) ([32]byte, error)
type portPreparedReply struct {
	Digest   string `json:"digest"`
	Prepared string `json:"prepared"`
}

type portCleanupReply struct {
	OK      bool      `json:"ok"`
	Digest  string    `json:"digest"`
	Intent  string    `json:"intent"`
	Attempt uuid.UUID `json:"attempt"`
	Record  string    `json:"record"`
}

const portCleanupPath = "/v1/awg/ports/cleanup-receipt"

// Resolve installation IDs only through locally owned configuration. The
// request supplies no directory, plan, kernel selector or cleanup command.
type PortCleanupReader func(context.Context, uuid.UUID, uuid.UUID) (awgports.CleanupEvidence, error)

func validCleanupPin(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 32 && [32]byte(b) != [32]byte{} && hex.EncodeToString(b) == s
}

func (s *Server) portCleanupReceipt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !pinnedPanelClient(r, s.cfg.Payload.PanelClientFingerprint) {
		w.WriteHeader(403)
		return
	}
	if r.Method != http.MethodPost {
		w.WriteHeader(405)
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery || r.Header.Get("Content-Type") != "application/json" {
		w.WriteHeader(400)
		return
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
	var q portCleanupQuery
	if err != nil || json.Unmarshal(b, &q) != nil || q.Node.String() != s.cfg.Payload.NodeID || q.Generation == uuid.Nil || q.Installation == uuid.Nil || q.Reservation == uuid.Nil || q.Nonce == uuid.Nil || !validCleanupPin(q.Scope) || q.Withdrawal != 3 && q.Withdrawal != 4 {
		w.WriteHeader(400)
		return
	}
	canonical, err := json.Marshal(q)
	if err != nil || !bytes.Equal(b, canonical) {
		w.WriteHeader(400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	e, err := s.cfg.AWGPortCleanup(ctx, q.Installation, q.Reservation)
	if err != nil || ctx.Err() != nil || !e.Valid() || e.Installation != q.Installation || e.Node != q.Node || e.Generation != q.Generation || e.Reservation != q.Reservation || q.Scope != hex.EncodeToString(e.Scope[:]) {
		// This response remains a conflict. It can identify one disabled
		// preparation for withdrawal but never confirms a release.
		if q.Withdrawal == 3 && s.cfg.portPrepared != nil && ctx.Err() == nil {
			scope, _ := hex.DecodeString(q.Scope)
			hash, f := s.cfg.portPrepared(ctx, q.Installation, q.Reservation, q.Generation, [32]byte(scope))
			if f == nil && hash != [32]byte{} && ctx.Err() == nil {
				payload, _ := json.Marshal(portPreparedReply{fmt.Sprintf("%x", sha256.Sum256(b)), hex.EncodeToString(hash[:])})
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(409)
				_, _ = w.Write(payload)
				return
			}
		}
		w.WriteHeader(409)
		return
	}
	raw, err := json.Marshal(portCleanupReply{true, fmt.Sprintf("%x", sha256.Sum256(b)), hex.EncodeToString(e.Intent[:]), e.Attempt, hex.EncodeToString(e.Record[:])})
	if err != nil {
		w.WriteHeader(500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}
