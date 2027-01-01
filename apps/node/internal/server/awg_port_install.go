package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/awgports"
)

type PortInstaller func(context.Context, awgports.InstallCommand) ([32]byte, error)

const portPreparePath = "/v1/awg/ports/prepare"

// A v1 ARM could open before the issuer committed. Never downgrade.
const portArmPath = "/v2/awg/ports/arm"

// A v2 COMMIT opened immediately, so it cannot represent a closed ACK.
const portCommitPath = "/v3/awg/ports/commit"
const portOpenPath = "/v3/awg/ports/open"

type portInstallReply struct {
	OK     bool   `json:"ok"`
	Digest string `json:"digest"`
	Intent string `json:"intent"`
}

func (s *Server) portInstall(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !pinnedPanelClient(r, s.cfg.Payload.PanelClientFingerprint) {
		w.WriteHeader(403)
		return
	}
	if r.Method != "POST" {
		w.WriteHeader(405)
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery || r.Header.Get("Content-Type") != "application/json" {
		w.WriteHeader(400)
		return
	}
	raw, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 2048))
	var q awgports.InstallCommand
	if e != nil || json.Unmarshal(raw, &q) != nil || q.Node.String() != s.cfg.Payload.NodeID || !q.Valid(r.URL.Path != portPreparePath) || (q.CommitOf != [16]byte{}) != (r.URL.Path == portCommitPath || r.URL.Path == portOpenPath) ||
		(q.OpenOf != [16]byte{}) != (r.URL.Path == portOpenPath) {
		w.WriteHeader(400)
		return
	}
	canonical, e := json.Marshal(q)
	if e != nil || !bytes.Equal(raw, canonical) {
		w.WriteHeader(400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	pin, e := s.cfg.portInstaller(ctx, q)
	intent := fmt.Sprintf("%x", pin)
	if e != nil || ctx.Err() != nil || pin == [32]byte{} || q.Intent != "" && q.Intent != intent {
		w.WriteHeader(409)
		return
	}
	b, e := json.Marshal(portInstallReply{true, fmt.Sprintf("%x", sha256.Sum256(raw)), intent})
	if e != nil {
		w.WriteHeader(500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(b)
}
