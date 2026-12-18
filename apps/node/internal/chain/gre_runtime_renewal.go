package chain

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core/subprocess"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

var errGREProcessChanged = errors.New("running GRE drawing or deadline changed")

// GREDrawingFingerprint binds the engine, its handoff and the physical GRE
// material, allowing only the revision metadata to advance in place.
func GREDrawingFingerprint(block *dto.NodeChain) ([sha256.Size]byte, error) {
	if block == nil || len(block.GRETunnels) != 1 {
		return [sha256.Size]byte{}, errGREProcessChanged
	}
	stable := compactBlock(block)
	leg := stable.GRETunnels[0]
	leg.Revision = ""
	stable.GRETunnels = []dto.ChainGRETunnel{leg}
	data, err := json.Marshal(stable)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(data), nil
}

// setGREProcessDeadlineLocked requires mu. An old callback may already be
// queued on mu when stopped, so it also checks the current process and date.
func (m *Manager) setGREProcessDeadlineLocked(proc *subprocess.Subprocess, until time.Time) {
	if m.greTimer != nil {
		m.greTimer.Stop()
	}
	m.greUntil = until
	m.greTimer = time.AfterFunc(time.Until(until), func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.proc == proc && m.greCancel != nil && !time.Now().Before(m.greUntil) {
			m.greCancel()
		}
	})
}

// RenewGREProcess keeps the already applied drawing and process while the
// caller switches the authenticated selector. Both operations are serialized
// with Apply, including the final process check and deadline update.
func (m *Manager) RenewGREProcess(ctx context.Context, linkID, predecessor, successor string, incumbentDrawing [sha256.Size]byte,
	switchSelector func(context.Context) (time.Time, error)) error {
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	fingerprint, err := GREDrawingFingerprint(m.accepted)
	if err != nil || fingerprint != incumbentDrawing || m.proc == nil || !m.proc.Running() || m.greCancel == nil ||
		m.accepted.GRETunnels[0].LinkID != linkID || m.accepted.GRETunnels[0].Revision != predecessor ||
		predecessor == successor || !time.Now().Before(m.greUntil) || switchSelector == nil {
		return errGREProcessChanged
	}
	ctx, cancel := context.WithDeadline(ctx, m.greUntil)
	defer cancel()
	until, err := switchSelector(ctx)
	if err != nil {
		return err
	}
	if !m.proc.Running() || !time.Now().Before(m.greUntil) || !until.After(m.greUntil) {
		m.greCancel()
		return errGREProcessChanged
	}
	block := *m.accepted
	leg := block.GRETunnels[0]
	leg.Revision = successor
	block.GRETunnels = []dto.ChainGRETunnel{leg}
	m.accepted = &block
	m.setGREProcessDeadlineLocked(m.proc, until)
	return nil
}
