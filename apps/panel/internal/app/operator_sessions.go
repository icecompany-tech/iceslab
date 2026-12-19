package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/auth"
	journal "github.com/icecompany-tech/iceslab/apps/panel/internal/journal/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/appsettings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
)

func registerOperatorSessions(routes *Shadow, p Parts, pool *pgxpool.Pool, cfg settings.APIStand, clientIP func(*http.Request) string) error {
	verifier, ok := p.Auth.(*auth.Verifier)
	if !ok {
		return errors.New("operator API requires the configured session verifier")
	}
	logins := journal.NewWriter(pool, p.Redis, kernel.SystemClock{}, p.Logger)
	sessions, err := auth.NewSessions(auth.NewDBStore(pool, p.Redis), verifier, auth.SessionConfig{
		TokenTTL:        cfg.Session.TokenTTL,
		LockoutFailures: cfg.Session.LockoutFailures,
		LockoutWindow:   cfg.Session.LockoutWindow,
		LockoutDuration: cfg.Session.LockoutDuration,
		RecordLogin: func(ctx context.Context, event auth.LoginAudit) error {
			return logins.RecordLogin(ctx, journal.Login(event))
		},
		LastSuccessfulLogin: logins.LastSuccessfulLogin,
		RecordAccountChange: func(ctx context.Context, db auth.AccountAuditDB, event auth.AccountAudit) error {
			party := journal.Party{Kind: "admin", ID: &event.AdminID, Label: event.AdminLabel}
			return journal.NewWriter(db, p.Redis, kernel.SystemClock{}, p.Logger).Record(ctx, journal.Entry{
				Action: event.Action, Actor: party, Target: party, Outcome: event.Outcome, Refusal: event.Refusal,
			})
		},
	})
	if err != nil {
		return fmt.Errorf("initialize operator sessions: %w", err)
	}
	panelSettings := appsettings.New(pool)
	patterns := sessions.Register(routes.main, auth.SessionHTTPOptions{
		ClientIP: clientIP, SecureCookie: cfg.Session.SecureCookie, PathPrefix: cfg.PathPrefix,
		PublicOrigin: func(ctx context.Context) (string, error) {
			host, err := panelSettings.SubscriptionPublicHost(ctx)
			if err != nil {
				return "", fmt.Errorf("read configured subscription host: %w", err)
			}
			if host != "" {
				return "https://" + host, nil
			}
			return cfg.PublicOrigin, nil
		},
	})
	for _, pattern := range patterns {
		_, path, _ := strings.Cut(pattern, " ")
		routes.patterns[path] = true
	}
	return nil
}
