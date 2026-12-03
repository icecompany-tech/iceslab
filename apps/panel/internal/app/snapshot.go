package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/mtls"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/squads"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

// snapshotHold is how long a long poll waits for a change before 304.
const snapshotHold = 25 * time.Second

// startSnapshot builds the subscription snapshot from the Subscribers context and
// serves it to `sub` over mTLS on its own listener, apart from the edge nginx sees.
func startSnapshot(ctx context.Context, cfg settings.SnapshotListener, pool *pgxpool.Pool, logger *slog.Logger) (func(), error) {
	tlsConfig, err := mtls.Server(cfg.CertFile, cfg.KeyFile, cfg.ClientCAFile)
	if err != nil {
		return nil, fmt.Errorf("mTLS: %w", err)
	}
	publisher := snapshot.NewPublisher(users.NewReader(pool), squads.NewReader(pool), kernel.SystemClock{})
	runCtx, cancel := context.WithCancel(ctx)
	go publisher.Run(runCtx, cfg.Every, func(err error) { logger.Warn("snapshot: build failed", "err", err) })

	server := &http.Server{
		Addr:              cfg.Listen,
		Handler:           snapshot.Handler(publisher, snapshotHold),
		TLSConfig:         tlsConfig,
		ReadHeaderTimeout: readHeaderTimeout,
	}
	go func() {
		logger.Info("snapshot listening", "addr", cfg.Listen, "every", cfg.Every)
		if err := server.ListenAndServeTLS("", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("snapshot: listener stopped", "err", err)
		}
	}()
	return func() {
		cancel()
		shutdownCtx, done := context.WithTimeout(context.Background(), shutdownTimeout)
		defer done()
		_ = server.Shutdown(shutdownCtx)
	}, nil
}

// RunSub is the role `sub`: it holds the snapshot pulled from the api. In slice 1 it
// answers only its liveness with the snapshot's age; the subscription itself is
// slice 2, and nothing sends clients here before B-2 and ARCH's word.
func RunSub(ctx context.Context, cfg settings.Sub, version string, logger *slog.Logger) error {
	tlsConfig, err := mtls.Client(cfg.CertFile, cfg.KeyFile, cfg.CAFile)
	if err != nil {
		return fmt.Errorf("mTLS: %w", err)
	}
	client := &http.Client{
		// Longer than the api's hold, so a long poll ends with its 304, not here.
		Timeout:   snapshotHold + 30*time.Second,
		Transport: &http.Transport{TLSClientConfig: tlsConfig, DisableCompression: true},
	}
	held := mirror.New(kernel.SystemClock{})
	go mirror.NewPuller(client, cfg.SnapshotURL, held, logger).Run(ctx)

	server := &http.Server{Addr: cfg.Listen, Handler: subHandler(held, version), ReadHeaderTimeout: readHeaderTimeout}
	done := make(chan error, 1)
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		done <- server.Shutdown(shutdownCtx)
	}()
	logger.Info("sub listening", "addr", cfg.Listen, "version", version)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("listen: %w", err)
	}
	if err := <-done; err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	return nil
}

func subHandler(held *mirror.Mirror, version string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != livenessPath {
			http.NotFound(w, r)
			return
		}
		s := held.State()
		body := map[string]any{
			"status": "ok", "version": version, "users": s.Users, "squads": s.Squads,
			"snapshot": s.Fingerprint,
		}
		if !s.BuiltAt.IsZero() {
			body["builtAt"] = s.BuiltAt.UTC().Format(time.RFC3339)
			body["receivedAt"] = s.ReceivedAt.UTC().Format(time.RFC3339)
		}
		if s.Alarm != "" {
			body["alarm"] = s.Alarm
		}
		httpjson.Write(w, http.StatusOK, body)
	})
}
