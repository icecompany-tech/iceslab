package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/chain"
	wire "github.com/icecompany-tech/iceslab/apps/node/internal/grewire"
)

type greControlCommand struct {
	wire.GRECommand
	revision uint64
}

// Admission is supplied locally by integration with the controller. It must
// return only a registered link, with the spec and deadline stored with the
// authenticated intent. The command body cannot supply either.
type greControlAdmission func(context.Context, greControlCommand) (greControlLink, error)

type greControlCoordinator interface {
	Generation() uuid.UUID
	Prepare(context.Context, chain.GREAttempt) error
	Prepared(uuid.UUID, uint64) (chain.GREProof, error)
	Probe(context.Context, uuid.UUID, uint64, chain.GREPeerConfirm) (chain.GREProof, error)
	Probed(uuid.UUID, uint64) (chain.GREProof, error)
	Activate(context.Context, chain.GREProof, chain.GREPeerConfirm) error
	Activated(uuid.UUID, uint64) (chain.GREProof, error)
	Withdraw(context.Context, uuid.UUID, uint64) error
}

var _ greControlCoordinator = (*chain.GRECoordinator)(nil)

type greControlLink struct {
	coordinator greControlCoordinator
	intent      chain.GREAttempt
	confirm     chain.GREPeerConfirm
	removeOnly  bool
	removed     func()
	renew       func(context.Context, greControlCommand) (chain.GREProof, error)
}

type greControlACK = wire.GREACK

func (s *Server) greControlHandler(admit greControlAdmission) http.Handler {
	return s.greControlHandlerWithClock(admit, time.Now)
}

func (s *Server) greControlHandlerWithClock(admit greControlAdmission, clock func() time.Time) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "POST only")
			return
		}
		if admit == nil || s.cfg.Payload == nil {
			http.NotFound(w, r)
			return
		}
		if !pinnedGREPanel(r, s.cfg.Payload.PanelClientFingerprint) {
			writeError(w, http.StatusUnauthorized, "GRE_UNAUTHORIZED", "panel mTLS identity required")
			return
		}
		body := http.MaxBytesReader(w, r.Body, 2048)
		defer body.Close()
		command, err := decodeGRECommand(body)
		if err != nil {
			writeError(w, http.StatusBadRequest, "GRE_INVALID", "invalid GRE command")
			return
		}
		node, err := uuid.Parse(s.cfg.Payload.NodeID)
		if err != nil || node != command.NodeID {
			writeError(w, http.StatusForbidden, "GRE_IDENTITY_MISMATCH", "wrong target agent")
			return
		}
		link, err := admit(r.Context(), command)
		intent := link.intent
		if err != nil || link.coordinator == nil || intent.Spec.LinkID != command.LinkID || intent.ID != command.AttemptID ||
			intent.Revision != command.revision || intent.LocalNode != command.NodeID || intent.PeerNode != command.PeerNodeID ||
			intent.PeerGeneration != command.PeerGeneration || link.removeOnly != (command.Command == wire.GRERemove) ||
			(!link.removeOnly && link.confirm == nil) {
			writeError(w, http.StatusConflict, "GRE_NOT_ADMITTED", "GRE command has no admitted intent")
			return
		}
		if link.coordinator.Generation() != command.Generation {
			writeError(w, http.StatusConflict, "GRE_STALE", "agent generation changed")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		now := clock()
		if !now.Before(intent.ValidUntil) || intent.ValidUntil.After(now.Add(wire.GREProofLifetime)) {
			writeError(w, http.StatusConflict, "GRE_STALE", "GRE attempt expired or invalid")
			return
		}
		ctx, cancelLease := context.WithTimeout(ctx, intent.ValidUntil.Sub(now))
		defer cancelLease()
		ack, err := link.apply(ctx, command)
		if err != nil {
			writeError(w, http.StatusConflict, "GRE_REFUSED", "GRE phase was refused")
			return
		}
		writeJSON(w, http.StatusOK, ack)
	})
}

func pinnedGREPanel(r *http.Request, fingerprint string) bool {
	pin, err := hex.DecodeString(fingerprint)
	if err != nil || len(pin) != sha256.Size || r.TLS == nil || !r.TLS.HandshakeComplete ||
		len(r.TLS.PeerCertificates) == 0 || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.VerifiedChains[0]) == 0 {
		return false
	}
	leaf := sha256.Sum256(r.TLS.PeerCertificates[0].Raw)
	verified := sha256.Sum256(r.TLS.VerifiedChains[0][0].Raw)
	return leaf == verified && subtle.ConstantTimeCompare(pin, leaf[:]) == 1
}

func decodeGRECommand(r io.Reader) (greControlCommand, error) {
	var cmd greControlCommand
	fields, err := readGREObject(r, "linkId", "revision", "attemptId", "nodeId", "peerNodeId", "generation", "peerGeneration", "command")
	if err != nil {
		return cmd, err
	}
	if err := json.Unmarshal(fields["command"], &cmd.Command); err != nil {
		return cmd, chain.ErrGREInvalid
	}
	switch cmd.Command {
	case wire.GREPrepare, wire.GREProbe, wire.GREActivate, wire.GRERemove:
	default:
		return cmd, chain.ErrGREInvalid
	}
	cmd.GREIdentity, cmd.revision, err = decodeGREIdentity(fields)
	return cmd, err
}

func (l greControlLink) apply(ctx context.Context, cmd greControlCommand) (greControlACK, error) {
	ack := greControlACK{GREIdentity: cmd.GREIdentity}
	c := l.coordinator
	var proof chain.GREProof
	var err error
	if l.renew != nil {
		proof, err := l.renew(ctx, cmd)
		if err != nil {
			return ack, err
		}
		ack.Phase, ack.ExpiresAt = wire.GREPhase(proof.Phase), &proof.ExpiresAt
		return ack, nil
	}
	switch cmd.Command {
	case wire.GREPrepare:
		intent := l.intent
		intent.ValidUntil = intent.ValidUntil.UTC()
		err = c.Prepare(ctx, intent)
		if err == nil {
			proof, err = c.Prepared(cmd.AttemptID, cmd.revision)
		}
	case wire.GREProbe:
		proof, err = c.Probe(ctx, cmd.AttemptID, cmd.revision, l.confirm)
	case wire.GREActivate:
		if proof, err = c.Probed(cmd.AttemptID, cmd.revision); err == nil {
			if err = c.Activate(ctx, proof, l.confirm); err == nil {
				proof, err = c.Activated(cmd.AttemptID, cmd.revision)
			}
		}
	case wire.GRERemove:
		ack.Phase = wire.GRERemoved
		if err := c.Withdraw(ctx, cmd.LinkID, cmd.revision); err != nil {
			return ack, err
		}
		if l.removed != nil {
			l.removed()
		}
		return ack, nil
	}
	if err != nil {
		return ack, err
	}
	ack.Phase, ack.ExpiresAt = wire.GREPhase(proof.Phase), &proof.ExpiresAt
	return ack, nil
}
