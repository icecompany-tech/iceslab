package server

import (
	"errors"
	"github.com/google/uuid"
)

// ConfigurePortCleanup keeps the receipt route absent until a local
// authority, exit generation and trusted nft executable are all configured.
func ConfigurePortCleanup(cfg *Config, lookup func(string) (string, bool)) error {
	invalid := errors.New("invalid AWG port receipt authority")
	if cfg == nil || lookup == nil || cfg.AWGPortCleanup != nil || cfg.AWGPortPermit != nil || cfg.AWGPortWithdraw != nil {
		return invalid
	}
	root, a := lookup("NODE_AWG_PORT_RECEIPT_DIR")
	g, b := lookup("NODE_AWG_PORT_GENERATION")
	digest, c := lookup("NODE_AWG_PORT_NFT_SHA256")
	write, enabled := lookup("NODE_AWG_PORT_WITHDRAW")
	if enabled && write != "1" {
		return invalid
	}
	if !a && !b && !c && !enabled {
		return nil
	}
	if !a || !b || !c || root == "" || cfg.Payload == nil || !validCleanupPin(digest) || !validCleanupPin(cfg.Payload.PanelClientFingerprint) {
		return invalid
	}
	node, nerr := uuid.Parse(cfg.Payload.NodeID)
	generation, gerr := uuid.Parse(g)
	if nerr != nil || node == uuid.Nil || node.String() != cfg.Payload.NodeID || gerr != nil || generation == uuid.Nil || generation.String() != g {
		return invalid
	}
	reader, permit, withdraw, err := newPortCleanupReader(cfg, root, node, generation, digest)
	if err != nil || reader == nil || permit == nil || enabled && withdraw == nil {
		return invalid
	}
	cfg.AWGPortCleanup = reader
	cfg.AWGPortPermit = permit
	if enabled {
		cfg.AWGPortWithdraw = withdraw
	}
	return nil
}
