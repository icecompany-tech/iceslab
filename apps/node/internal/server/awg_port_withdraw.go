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

type PortWithdrawer func(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, int64, [32]byte, [32]byte) error

// Success is not a release receipt. The panel must still fetch fresh evidence.
func (s *Server) portWithdraw(w http.ResponseWriter, r *http.Request) {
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

	var q portWithdrawalQuery
	if err != nil || json.Unmarshal(b, &q) != nil || q.Node.String() != s.cfg.Payload.NodeID || q.Generation == uuid.Nil || q.Installation == uuid.Nil || q.Reservation == uuid.Nil || q.Nonce == uuid.Nil || !validCleanupPin(q.Scope) || !validCleanupPin(q.Intent) || q.Withdrawal != 3 && q.Withdrawal != 4 {
		w.WriteHeader(400)
		return
	}
	canonical, err := json.Marshal(q)
	if err != nil || !bytes.Equal(b, canonical) {
		w.WriteHeader(400)
		return
	}
	scope, _ := hex.DecodeString(q.Scope)
	intent, _ := hex.DecodeString(q.Intent)
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if s.cfg.AWGPortWithdraw(ctx, q.Installation, q.Reservation, q.Generation, q.Withdrawal, [32]byte(scope), [32]byte(intent)) != nil || ctx.Err() != nil {
		w.WriteHeader(409)
		return
	}
	raw, err := json.Marshal(portWithdrawalReply{true, fmt.Sprintf("%x", sha256.Sum256(b))})
	if err != nil {
		w.WriteHeader(500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}
