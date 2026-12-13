// Package app puts the api role together: stores, gates, routes and the handover
// of everything else to the old backend.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/journal"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/clientip"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/gate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/telegram"
)

const (
	readHeaderTimeout = 10 * time.Second
	shutdownTimeout   = 15 * time.Second
	startupTimeout    = 30 * time.Second
)

// RunAPI serves until ctx ends. The stores have to answer at start, as the old
// backend's do: a panel that starts without them only fails later and worse.
func RunAPI(ctx context.Context, cfg settings.Settings, version string, logger *slog.Logger) error {
	startCtx, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	if err := schema.Up(startCtx, cfg.DatabaseURL); err != nil {
		return fmt.Errorf("schema: %w", err)
	}
	return runHTTPRole(ctx, startCtx, cfg, version, logger, func(p Parts, _ *pgxpool.Pool) (http.Handler, error) {
		return NewHandler(p)
	})
}

// Both HTTP roles share the same gates and credential verifier. Each listener
// receives exactly one router; a failed write cannot fall through to Fastify.
func runHTTPRole(ctx, startCtx context.Context, cfg settings.Settings, version string, logger *slog.Logger, routes func(Parts, *pgxpool.Pool) (http.Handler, error)) error {
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("database: %w", err)
	}
	defer pool.Close()
	if err := pool.Ping(startCtx); err != nil {
		return fmt.Errorf("database: %w", err)
	}
	redisOptions, err := redis.ParseURL(cfg.RedisURL)
	if err != nil {
		return fmt.Errorf("REDIS_URL: %w", err)
	}
	client := redis.NewClient(redisOptions)
	defer func() { _ = client.Close() }()
	if err := client.Ping(startCtx).Err(); err != nil {
		return fmt.Errorf("redis: %w", err)
	}

	handler, err := routes(Parts{
		Redis:    client,
		Settings: cfg,
		Version:  version,
		Logger:   logger,
		Gates:    gate.NewStore(client),
		Alerts:   telegram.New(cfg.TelegramToken, cfg.TelegramChat, logger),
		Auth: auth.NewVerifier(cfg.JWTSecret, auth.NewDBStore(pool, client), kernel.SystemClock{}, func(what string, err error) {
			logger.Warn("auth", "what", what, "err", err)
		}),
		Client: clientip.New(cfg.TrustProxyHops),
	}, pool)
	if err != nil {
		return err
	}

	if cfg.Snapshot.On() {
		if err := journal.CheckSchema(startCtx, pool); err != nil {
			return fmt.Errorf("snapshot: %w", err)
		}
		stop, err := startSnapshot(ctx, cfg.Snapshot, pool, logger)
		if err != nil {
			return fmt.Errorf("snapshot: %w", err)
		}
		defer stop()
	}

	server := &http.Server{Addr: cfg.Listen, Handler: handler, ReadHeaderTimeout: readHeaderTimeout}
	done := make(chan error, 1)
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		done <- server.Shutdown(shutdownCtx)
	}()
	logger.Info("api listening", "addr", cfg.Listen, "version", version, "hops", cfg.TrustProxyHops, "probe", cfg.EdgeProbe)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("listen: %w", err)
	}
	if err := <-done; err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	return nil
}
