// Package app assembles the HTTP and background roles of the panel.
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
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/clientip"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/gate"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/telegram"
)

const (
	readHeaderTimeout = 10 * time.Second
	shutdownTimeout   = 15 * time.Second
	startupTimeout    = 30 * time.Second
)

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

	var publisher *snapshot.Publisher
	var refresh func()
	if cfg.Snapshot.On() {
		publisher = snapshot.NewPublisher(snapshotSource(pool), kernel.SystemClock{})
		refresh = publisher.RequestRefresh
	}
	handler, err := routes(Parts{
		refreshSubscriptions: refresh,
		Redis:                client,
		Settings:             cfg,
		Version:              version,
		Logger:               logger,
		Gates:                gate.NewStore(client),
		Alerts:               telegram.New(cfg.TelegramToken, cfg.TelegramChat, logger),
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
		stop, err := startSnapshot(ctx, cfg.Snapshot, pool, logger, publisher)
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
