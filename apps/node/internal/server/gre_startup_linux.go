package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"github.com/icecompany-tech/iceslab/apps/node/internal/chain"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
	wire "github.com/icecompany-tech/iceslab/apps/node/internal/grewire"
)

func (s *Server) configureGREStartup(cfg GREStartup) error {
	pin, pinErr := hex.DecodeString(s.cfg.Payload.PanelClientFingerprint)
	if cfg.Authority == nil || s.cfg.Chain == nil || pinErr != nil || len(pin) != sha256.Size || !filepath.IsAbs(cfg.StateDir) {
		return chain.ErrGREUnsupported
	}
	canonical, err := filepath.EvalSymlinks(cfg.StateDir)
	if err != nil || canonical != filepath.Clean(cfg.StateDir) {
		return fmt.Errorf("%w: GRE state directory must have a canonical path", chain.ErrGREUnsupported)
	}
	fi, err := os.Stat(canonical)
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		return fmt.Errorf("%w: GRE state directory must be private", chain.ErrGREUnsupported)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || st.Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("%w: GRE state directory must be owned by the agent", chain.ErrGREUnsupported)
	}
	for _, binary := range []string{"nft", "ip", "ping"} {
		if _, err := exec.LookPath(binary); err != nil {
			return fmt.Errorf("%w: required GRE tool %s: %w", chain.ErrGREUnsupported, binary, err)
		}
	}
	err = s.installGREEndpoints(func(ctx context.Context, intent wire.GREAdmittedIntent, slot int, spec chain.GRESpec) (greAdmission, error) {
		withdraws, err := cfg.Authority.Admit(ctx, intent)
		if err != nil {
			return greAdmission{}, err
		}
		manager, err := chain.NewGREManager(chain.GREConfig{Slot: slot,
			StatePath: filepath.Join(canonical, fmt.Sprintf("gre-l%d.json", slot))})
		if err != nil {
			return greAdmission{}, err
		}
		gate, err := chain.NewGREKernelGate(manager, spec)
		if err != nil {
			return greAdmission{}, err
		}
		coordinator, err := chain.NewGRECoordinatorForGeneration(manager, gate, intent.Generation)
		if err != nil {
			return greAdmission{}, err
		}
		return greAdmission{coordinator: coordinator, confirm: grePeerConfirmer(cfg.Authority, intent.GREIdentity), withdraws: withdraws}, nil
	})
	if err != nil {
		return err
	}
	if s.greRetired != nil {
		liveRetired := s.greRetired
		s.greRetired = func(legs []dto.ChainGRETunnel) bool {
			return liveRetired(legs) || durableGREWithdrawal(canonical, legs)
		}
	}
	return nil
}

func grePeerConfirmer(authority GREAuthority, local wire.GREIdentity) chain.GREPeerConfirm {
	peer := local
	peer.NodeID, peer.PeerNodeID = peer.PeerNodeID, peer.NodeID
	peer.Generation, peer.PeerGeneration = peer.PeerGeneration, peer.Generation
	return func(ctx context.Context, attempt chain.GREAttempt, phase chain.GREPhase) (chain.GREProof, error) {
		ack, material, err := authority.PeerProof(ctx, peer, wire.GREPhase(phase))
		if err != nil {
			return chain.GREProof{}, err
		}
		if ack.GREIdentity != peer || ack.Phase != wire.GREPhase(phase) || ack.ExpiresAt == nil ||
			material.LinkID != peer.LinkID.String() || material.Revision != peer.Revision {
			return chain.GREProof{}, chain.ErrGREUnverified
		}
		spec, _, err := greMaterial(peer.LinkID, material)
		if err != nil {
			return chain.GREProof{}, err
		}
		return chain.GREProof{Attempt: ack.AttemptID, LocalNode: ack.NodeID, PeerNode: ack.PeerNodeID,
			Generation: ack.Generation, Phase: phase, Revision: attempt.Revision, Spec: spec, ExpiresAt: *ack.ExpiresAt}, nil
	}
}
