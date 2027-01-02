package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/journal"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/publicsub"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/snapshot"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/mtls"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract/productaccess"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/squads"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

// snapshotHold is how long a long poll waits for a change before 304.
const snapshotHold = 25 * time.Second

// Read memberships and grants from the same revision. Otherwise an atomic move
// between squads could pair an old membership with a newly widened host grant.
func snapshotSource(pool *pgxpool.Pool) snapshot.Source {
	return func(ctx context.Context) (snapshot.Snapshot, error) {
		var result snapshot.Snapshot
		opts := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
		err := pgx.BeginTxFunc(ctx, pool, opts, func(tx pgx.Tx) error {
			var err error
			if result.Users, err = users.NewReader(tx).SnapshotUsers(ctx); err != nil {
				return fmt.Errorf("read users: %w", err)
			}
			if result.Squads, err = squads.NewReader(tx).SnapshotSquads(ctx); err != nil {
				return fmt.Errorf("read squads: %w", err)
			}
			result.DirectSettings, err = snapshot.ReadDirectSettings(ctx, tx)
			if err != nil {
				return fmt.Errorf("read direct settings: %w", err)
			}
			result.ProductAccess, err = productaccess.Load(ctx, tx)
			if err != nil {
				return fmt.Errorf("read subscription product access: %w", err)
			}
			if err := projectPersonalSources(ctx, tx, result.ProductAccess, kernel.SystemClock{}.Now()); err != nil {
				return fmt.Errorf("project subscription personal sources: %w", err)
			}
			result.DirectHosts, err = snapshot.ReadDirectHosts(ctx, tx)
			if err != nil {
				return fmt.Errorf("read direct hosts: %w", err)
			}
			result.DirectHosts, err = filterRegionalHosts(ctx, tx, result.DirectHosts)
			if err != nil {
				return fmt.Errorf("check regional exits: %w", err)
			}
			result.AWGPeers, err = snapshot.ReadAWGPeers(ctx, tx, result.DirectHosts)
			if err != nil {
				return fmt.Errorf("read AWG peers: %w", err)
			}
			if err := projectDeviceProfiles(ctx, tx, &result, uuid.Nil); err != nil {
				return err
			}
			result.CascadeRecords, err = snapshot.ReadCascadeRecords(ctx, tx, result.DirectHosts)
			if err != nil {
				return fmt.Errorf("read cascades: %w", err)
			}
			return nil
		})
		if err != nil {
			return snapshot.Snapshot{}, fmt.Errorf("read subscription snapshot: %w", err)
		}
		return result, nil
	}
}

// startSnapshot builds the subscription snapshot from the Subscribers context and
// serves it to `sub` over mTLS on its own listener, apart from the edge nginx sees.
func startSnapshot(ctx context.Context, cfg settings.SnapshotListener, pool *pgxpool.Pool, logger *slog.Logger, publisher *snapshot.Publisher) (func(), error) {
	tlsConfig, err := mtls.Server(cfg.CertFile, cfg.KeyFile, cfg.ClientCAFile)
	if err != nil {
		return nil, fmt.Errorf("mTLS: %w", err)
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return nil, fmt.Errorf("snapshot listen: %w", err)
	}
	var workers sync.WaitGroup
	runCtx, cancel := context.WithCancel(ctx)
	workers.Go(func() {
		publisher.Run(runCtx, cfg.Every, func(err error) { logger.Warn("snapshot: build failed", "err", err) })
	})

	mux := http.NewServeMux()
	mux.Handle(devicePath, deviceHandler(users.NewHWIDWriter(pool), cfg.HWIDMaxDevices))
	mux.Handle(journal.Path, journal.NewHandler(pool, func(ctx context.Context, tx pgx.Tx, id uuid.UUID, hash, hwid, family string) error {
		return users.ReplayHWIDEnrollment(ctx, tx, id, hash, hwid, family, cfg.HWIDMaxDevices)
	}))
	mux.Handle("/", snapshot.Handler(publisher, snapshotHold))
	server := &http.Server{
		Addr:              cfg.Listen,
		Handler:           mux,
		TLSConfig:         tlsConfig,
		BaseContext:       func(net.Listener) context.Context { return runCtx },
		ReadHeaderTimeout: readHeaderTimeout,
	}
	workers.Go(func() {
		logger.Info("snapshot listening", "addr", cfg.Listen, "every", cfg.Every)
		if err := server.ServeTLS(ln, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
			cancel()
			logger.Error("snapshot: listener stopped", "err", err)
		}
	})
	return func() {
		cancel()
		shutdownCtx, done := context.WithTimeout(context.Background(), shutdownTimeout)
		defer done()
		if err := server.Shutdown(shutdownCtx); err != nil {
			_ = server.Close()
		}
		workers.Wait()
	}, nil
}

// RunSub is the role `sub`: it holds the snapshot pulled from the api. In slice 1 it
// answers only its liveness with the snapshot's age; the subscription itself is
// slice 2, and nothing sends clients here before B-2 and ARCH's word.
func RunSub(ctx context.Context, cfg settings.Sub, version string, logger *slog.Logger) error {
	client, err := subClient(cfg)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	defer func() { _ = ln.Close() }()
	ctx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	var history *journal.History
	defer func() {
		if history != nil {
			history.Close()
		}
	}()
	defer workers.Wait()
	defer cancel()
	held := mirror.New(kernel.SystemClock{})
	if cfg.RequireProductAccess {
		held.RequireProductAccess()
	}
	puller := mirror.NewPuller(client, cfg.SnapshotURL, held, logger)
	workers.Go(func() { puller.Run(ctx) })

	// Only an explicitly bound loopback address serves subscriber requests.
	handler := subRouteHandler(false, held, version, nil, nil, "", nil, nil)
	if subListenIsLoopback(cfg.Listen) {
		upstream, e := url.Parse(cfg.SnapshotURL)
		if e != nil {
			return errors.New("invalid snapshot URL")
		}
		endpoint := func(path string) string { return upstream.ResolveReference(&url.URL{Path: path}).String() }
		capacity := cfg.JournalCapacity
		if capacity == 0 {
			capacity = settings.DefaultJournalCapacity
		}
		if cfg.FetchJournalDir != "" {
			history, err = journal.OpenHistory(cfg.FetchJournalDir, capacity)
			if err != nil {
				return fmt.Errorf("open snapshot journal history: %w", err)
			}
			workers.Go(func() {
				if err := history.Run(ctx, client, endpoint(journal.Path)); err != nil && ctx.Err() == nil {
					logger.Error("fetch journal stopped")
				}
			})
		}
		queue := journal.NewQueue(capacity)
		workers.Go(func() {
			if err := queue.Run(ctx, client, endpoint(journal.Path)); err != nil && ctx.Err() == nil {
				logger.Error("subscription journal stopped")
			}
		})
		prefix := cfg.PathPrefix
		if prefix == "" {
			prefix = "/sub"
		}
		origin := cfg.PublicOrigin
		if origin == "" {
			origin = "http://" + cfg.Listen
		}
		subscription := subscriptionHTTP{history: history, migration: cfg.HappMigration, devices: newDevicePatterns(), held: held, queue: queue, prefix: prefix, origin: origin, countries: publicsub.NewCountryCache(kernel.SystemClock{}), clock: kernel.SystemClock{}, check: func(ctx context.Context, p devicePayload) (contract.HWIDCheck, error) {
			return askDevice(ctx, client, endpoint(devicePath), p)
		}}
		handler = subRouteHandler(true, held, version, queue, history, prefix,
			subscriptionPeer(limitSubscription(subscription, prefix, cfg.RateLimitIP, cfg.RateLimitToken, time.Now), cfg.TrustProxyHops),
			http.HandlerFunc(subscription.servePageAPI))
	}
	server := &http.Server{Addr: cfg.Listen, Handler: handler, ReadHeaderTimeout: readHeaderTimeout}
	done := make(chan error, 1)
	workers.Go(func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		err := server.Shutdown(shutdownCtx)
		if err != nil {
			_ = server.Close()
		}
		done <- err
	})
	logger.Info("sub listening", "addr", cfg.Listen, "version", version)
	if err := server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("listen: %w", err)
	}
	if err := <-done; err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	return nil
}

func subListenIsLoopback(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return false
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}

// subRouteHandler keeps the non-loopback role deliberately liveness-only. The
// full subscription and public-page routes are composed only after the mTLS
// snapshot client has been constructed for a loopback listener.
func subRouteHandler(loopback bool, held *mirror.Mirror, version string, queue *journal.Queue, history *journal.History, prefix string, subscription, page http.Handler) http.Handler {
	if !loopback {
		return subHandler(held, version)
	}
	mux := http.NewServeMux()
	mux.Handle(livenessPath, subHealth(held, version, queue, history))
	if prefix == "" {
		prefix = "/sub"
	}
	if subscription == nil {
		subscription = http.NotFoundHandler()
	}
	if page == nil {
		page = http.NotFoundHandler()
	}
	mux.Handle(prefix+"/", subscription)
	mux.Handle(publicPagePath, page)
	return mux
}

func subHandler(held *mirror.Mirror, version string) http.Handler {
	return subHealth(held, version, nil, nil)
}

func subHealth(held *mirror.Mirror, version string, queue *journal.Queue, history *journal.History) http.Handler {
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
		if queue != nil {
			pending, dropped := queue.Stats()
			body["journalCapacity"] = queue.Capacity()
			body["journalPending"], body["journalDropped"] = pending, dropped
		}
		if history != nil {
			status := history.Status()
			body["fetchWrites"], body["fetchWriteErrors"] = status.Writes, status.WriteErrors
			body["fetchWriting"], body["fetchUncertain"] = status.Writing, status.Uncertain
			body["fetchPending"], body["fetchRefused"], body["fetchJournalFailed"] = status.Pending, status.Refused, status.Failed
		}
		if !s.BuiltAt.IsZero() {
			body["builtAt"] = s.BuiltAt.UTC().Format(time.RFC3339)
			body["receivedAt"] = s.ReceivedAt.UTC().Format(time.RFC3339)
		}
		if !s.CheckedAt.IsZero() {
			body["checkedAt"] = s.CheckedAt.UTC().Format(time.RFC3339Nano)
			body["expiresAt"] = s.ExpiresAt.UTC().Format(time.RFC3339Nano)
			body["retentionWarning"] = s.Expiring
		}
		if s.Alarm != "" {
			body["alarm"] = s.Alarm
		}
		httpjson.Write(w, http.StatusOK, body)
	})
}
