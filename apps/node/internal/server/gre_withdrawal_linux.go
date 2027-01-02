package server

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/chain"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
	wire "github.com/icecompany-tech/iceslab/apps/node/internal/grewire"
)

func durableGREWithdrawal(stateDir string, legs []dto.ChainGRETunnel) bool {
	if !filepath.IsAbs(stateDir) || len(legs) == 0 {
		return false
	}
	canonical, err := filepath.EvalSymlinks(stateDir)
	if err != nil || canonical != filepath.Clean(stateDir) || !privateGREWithdrawalPath(canonical, true, 0o700) {
		return false
	}
	for _, leg := range legs {
		link, err := uuid.Parse(leg.LinkID)
		revision := greRevision(leg.Revision)
		if err != nil || revision == 0 {
			return false
		}
		spec, slot, err := greMaterial(link, wire.ChainGRETunnel(leg))
		if err != nil {
			return false
		}
		statePath := filepath.Join(canonical, fmt.Sprintf("gre-l%d.json", slot))
		if !privateGREWithdrawalPath(statePath, false, 0o600) {
			return false
		}
		manager, err := chain.NewGREManager(chain.GREConfig{Slot: slot, StatePath: statePath})
		if err != nil {
			return false
		}
		complete, err := manager.WithdrawalComplete(link, revision, spec.InnerLocal, spec.InnerPeer)
		if err != nil || !complete {
			return false
		}
	}
	return true
}

func privateGREWithdrawalPath(path string, directory bool, mode os.FileMode) bool {
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode().Perm() != mode || (directory && !fi.IsDir()) || (!directory && !fi.Mode().IsRegular()) {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Uid == uint32(os.Geteuid())
}
