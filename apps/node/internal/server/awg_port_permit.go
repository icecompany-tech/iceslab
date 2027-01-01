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

type PortPermitReader func(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, [32]byte, [32]byte) error

// A permit check never installs a rule or produces a cleanup receipt.
func (s *Server) portPermit(w http.ResponseWriter, r *http.Request) {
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

	var q portPermitQuery
	if err != nil || json.Unmarshal(b, &q) != nil || q.Node.String() != s.cfg.Payload.NodeID || q.Generation == uuid.Nil || q.Installation == uuid.Nil || q.Reservation == uuid.Nil || q.Nonce == uuid.Nil || !validCleanupPin(q.Scope) || !validCleanupPin(q.Intent) {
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
	if s.cfg.AWGPortPermit(ctx, q.Installation, q.Reservation, q.Generation, [32]byte(scope), [32]byte(intent)) != nil || ctx.Err() != nil {
		w.WriteHeader(409)
		return
	}
	raw, err := json.Marshal(portPermitReply{true, fmt.Sprintf("%x", sha256.Sum256(b))})
	if err != nil {
		w.WriteHeader(500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}
