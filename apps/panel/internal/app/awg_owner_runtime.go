package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/mtls"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices"
)

// ConfigureAWGDeviceLeases only records or verifies the panel's protocol
// selection. It never opens an owner listener or sends a device command.
func ConfigureAWGDeviceLeases(parent context.Context, cfg settings.AWGOwner, enable bool) error {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return errors.New("AWG lease database unavailable")
	}
	defer pool.Close()
	store := awgdevices.NewStore(pool)
	agent := fleet.NewUserTransport(fleet.NewNodes(pool))
	defer agent.CloseIdleConnections()
	op := store.VerifyDeviceLeases
	if enable {
		op = store.EnableDeviceLeases
	}
	if err := op(ctx, awgdevices.Target{NodeID: cfg.NodeID, BindingID: cfg.BindingID}, cfg.ProfileID, cfg.Generation3, agent.CheckAWGDeviceLease); err != nil {
		return errors.New("AWG v3 enrollment not confirmed, check database, target, generation, live agent readiness and existing delivery mode")
	}
	return nil
}

// RunAWGOwner has its own listener and trust root. Never mount this handler
// on the operator API or the public subscription service.
func RunAWGOwner(ctx context.Context, lookup func(string) (string, bool)) error {
	cfg, err := settings.AWGOwnerFromEnv(lookup)
	if err != nil {
		return fmt.Errorf("owner settings: %w", err)
	}
	endpoint := AWGOwnerEndpoint{
		ClientSHA256: cfg.ClientSHA256, ProfileID: cfg.ProfileID, Host: cfg.Host, Generation3: cfg.Generation3,
		Target: awgdevices.Target{NodeID: cfg.NodeID, BindingID: cfg.BindingID},
	}
	link, err := mtls.Server(cfg.CertFile, cfg.KeyFile, cfg.ClientCAFile)
	if err != nil {
		return errors.New("AWG owner TLS configuration unavailable")
	}
	link.VerifyConnection = func(state tls.ConnectionState) error {
		if !endpoint.trusted(&state) {
			return errors.New("untrusted AWG owner")
		}
		return nil
	}
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return errors.New("AWG owner database configuration invalid")
	}
	defer pool.Close()
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	err = pool.Ping(probe)
	cancel()
	if err != nil {
		return errors.New("AWG owner database unavailable")
	}
	agent := fleet.NewUserTransport(fleet.NewNodes(pool))
	defer agent.CloseIdleConnections()
	store := awgdevices.NewStore(pool)
	if cfg.RequireLease {
		check, stop := context.WithTimeout(ctx, 5*time.Second)
		err = store.VerifyDeviceLeases(check, endpoint.Target, cfg.ProfileID, cfg.Generation3, agent.CheckAWGDeviceLease)
		stop()
		if err != nil {
			return errors.New("AWG v3 owner target is not ready")
		}
	}
	endpoint.portPool = pool
	handler := endpoint.Handler(store, agent)
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.Listen)
	if err != nil {
		return errors.New("AWG owner listener unavailable")
	}
	return servePrivateAWG(ctx, listener, link, handler, 65*time.Second, 90*time.Second)
}

func servePrivateAWG(ctx context.Context, listener net.Listener, link *tls.Config, handler http.Handler, operation, drainLimit time.Duration) error {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	srv := &http.Server{
		TLSConfig:                    link,
		Protocols:                    protocols,
		DisableGeneralOptionsHandler: true,
		ErrorLog:                     log.New(io.Discard, "", 0),
		ReadHeaderTimeout:            5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: drainLimit, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, cancel := context.WithTimeout(r.Context(), operation)
			defer cancel()
			handler.ServeHTTP(w, r.WithContext(op))
		}),
	}
	done := make(chan error, 1)
	go func() { done <- srv.ServeTLS(listener, "", "") }()
	select {
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) && ctx.Err() != nil {
			return nil
		}
		return errors.New("private AWG TLS server stopped")
	case <-ctx.Done():
		// Give the bounded delivery and any compensating withdrawal time to finish.
		drain, cancel := context.WithTimeout(context.Background(), drainLimit)
		defer cancel()
		if err := srv.Shutdown(drain); err != nil {
			_ = srv.Close()
			return errors.New("private AWG shutdown incomplete")
		}
		if !errors.Is(<-done, http.ErrServerClosed) {
			return errors.New("private AWG TLS server failed")
		}
		return nil
	}
}
