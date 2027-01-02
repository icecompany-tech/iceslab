package server

import (
	"context"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/awgports"
	"github.com/icecompany-tech/iceslab/apps/node/internal/nativegre"
)

func TestAWGPortInstallRequiresGRE(t *testing.T) {
	cfg := Config{}
	if ConfigurePortInstallation(&cfg, nil, nil) == nil {
		t.Fatal("unconfigured installation accepted")
	}
	cfg.AWGPortCleanup = (&awgports.ReceiptSource{}).Read
	cfg.AWGPortPermit = (&awgports.ReceiptSource{}).CheckPermit
	lookup := func(context.Context, awgports.ReservationRef) (nativegre.AWGPortGrant, error) {
		t.Fatal("unconfigured runtime queried reservation")
		return nativegre.AWGPortGrant{}, nil
	}
	if ConfigurePortInstallation(&cfg, nil, lookup) == nil || ConfigurePortInstallation(&cfg, &nativegre.RecoveredExecutor{}, lookup) == nil ||
		cfg.portInstaller != nil || cfg.portController != nil || cfg.portPrepared != nil {
		t.Fatal("partial port installation configuration")
	}
}
