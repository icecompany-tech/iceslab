package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/mtls"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports"
	"github.com/jackc/pgx/v5/pgxpool"
)

// RunAWGPortLookup runs only the reverse authorization endpoint. Its pool
// must be independent of the install worker which waits for exit replies.
func RunAWGPortLookup(ctx context.Context, lookup func(string) (string, bool)) error {
	cfg, e := settings.AWGPortLookupFromEnv(lookup)
	if e != nil {
		return fmt.Errorf("read AWG port lookup settings: %w", e)
	}
	link, e := mtls.Server(cfg.CertFile, cfg.KeyFile, cfg.ClientCAFile)
	if e != nil {
		return errors.New("port lookup TLS configuration unavailable")
	}
	pool, e := pgxpool.New(ctx, cfg.DatabaseURL)
	if e != nil {
		return errors.New("port lookup database configuration invalid")
	}
	defer pool.Close()
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	// Check schema readiness before accepting any agent connections.
	e = awgports.CheckLookupSchema(probe, pool)
	cancel()
	if e != nil {
		return errors.New("port lookup database unavailable")
	}
	ln, e := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.Listen)
	if e != nil {
		return errors.New("port lookup listener unavailable")
	}
	return servePrivateAWG(ctx, ln, link, AWGPortLookupHandler{Pool: pool}, time.Second, 3*time.Second)
}
