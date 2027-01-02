package server

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/awgports"
	"github.com/icecompany-tech/iceslab/apps/node/internal/nativegre"
)

type portLocalAuthority struct {
	src              *awgports.ReceiptSource
	node, generation uuid.UUID
}

// ConfigurePortInstallation requires the same controller and recovered
// executor as the live GRE exit. A receipt reader alone cannot enable it.
func ConfigurePortInstallation(cfg *Config, runtime *nativegre.RecoveredExecutor, lookup nativegre.AWGPortLookup) error {
	if cfg == nil || cfg.AWGPortCleanup == nil || cfg.AWGPortPermit == nil || cfg.portController != nil {
		return errors.New("missing port receipt authority")
	}
	claim, err := runtime.PortInstaller(cfg.NativeGRE, lookup)
	if err != nil {
		return err
	}
	if err = attachPortInstallation(cfg, claim); err != nil {
		return err
	}
	cfg.portController = cfg.NativeGRE
	return nil
}

func attachPortInstallation(cfg *Config, claim func(context.Context, awgports.InstallCommand) (*awgports.PortClaim, error)) error {
	if cfg == nil || cfg.portInstaller != nil || cfg.portLocal.src == nil || cfg.AWGPortWithdraw == nil || claim == nil {
		return errors.New("missing port installation authority")
	}
	installer := &awgports.InstallSource{Authority: cfg.portLocal.src, Claim: claim}
	cfg.portInstaller = installer.Install
	cfg.portPrepared = cfg.portLocal.src.PreparedIntent
	return nil
}

func newPortCleanupReader(cfg *Config, root string, node, generation uuid.UUID, digest string) (PortCleanupReader, PortPermitReader, PortWithdrawer, error) {
	src, err := awgports.OpenReceiptSource(root, node, generation, digest)
	if err != nil {
		return nil, nil, nil, err
	}
	cfg.portLocal = portLocalAuthority{src: src, node: node, generation: generation}
	return src.Read, src.CheckPermit, (awgports.WithdrawalSource{Authority: src}).Withdraw, nil
}
