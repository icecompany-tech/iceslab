package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/alerts/webhooks"
	journal "github.com/icecompany-tech/iceslab/apps/panel/internal/journal/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/squads"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
)

type userManagementWriter interface {
	users.UpdateWriter
	users.ActionWriter
}

// NewUserUpdateHandler serves operator user edits and actions on the stand.
func NewUserUpdateHandler(p Parts, writer userManagementWriter) http.Handler {
	mux := http.NewServeMux()
	api := humago.New(mux, apiConfig(p.Version))
	api.UseMiddleware(limitReadPathParams)
	routes := authenticatedRoutes(api, p.Auth, httpjson.ParseBody)
	registerUserWrites(routes, writer)
	edge, policy, _ := edgeGates(p)
	return edge.Wrap(func(*http.Request) bool { return true }, policy.Wrap(edge.Limit(mux)))
}

type userUpdateEffects struct {
	nodes         *membership.Queue
	notifications *webhooks.Queue
	logger        *slog.Logger
}

func (e userUpdateEffects) RecordUserAudit(ctx context.Context, tx pgx.Tx, event users.UserAudit) error {
	actor, err := operatorAuditActor(ctx)
	if err != nil {
		return err
	}
	err = journal.NewWriter(tx, nil, kernel.SystemClock{}, e.logger).Record(ctx, journal.Entry{
		Action: event.Action, Actor: actor, Target: journal.Party{Kind: "user", ID: event.TargetID, Label: event.TargetLabel}, Outcome: "ok", Detail: event.Detail,
	})
	if err != nil {
		return fmt.Errorf("record user change: %w", err)
	}
	return nil
}

func (e userUpdateEffects) EnqueueUserUpdate(ctx context.Context, tx pgx.Tx, event users.UserUpdateEvent) error {
	if event.ReconcileMembership {
		if err := e.nodes.EnqueueMembership(ctx, tx, event.UserID); err != nil {
			return fmt.Errorf("schedule updated user on nodes: %w", err)
		}
	}
	var from, to string
	if event.StatusChange != nil {
		from, to = event.StatusChange.From, event.StatusChange.To
	}
	notification := webhooks.UserUpdate{
		Lifecycle: event.Lifecycle, Username: event.Username,
		UserID: event.UserID, Changes: event.Changes, From: from, To: to,
		TrafficResetPreviousBytes: event.TrafficResetPreviousBytes,
	}
	if err := e.notifications.EnqueueUserUpdate(ctx, tx, notification); err != nil {
		return fmt.Errorf("schedule user update notifications: %w", err)
	}
	return nil
}

func RunUserUpdateStand(ctx context.Context, cfg settings.Settings, notify settings.Notifications, version string, logger *slog.Logger) error {
	startCtx, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	return runHTTPRole(ctx, startCtx, cfg, version, logger.With("role", "user-update-stand"), func(p Parts, pool *pgxpool.Pool) (http.Handler, error) {
		writer, err := newUserManagementWriter(pool, notify, logger)
		if err != nil {
			return nil, err
		}
		writer.OnAccessCommitted = p.refreshSubscriptions
		return NewUserUpdateHandler(p, writer), nil
	})
}

func registerUserWrites(api huma.API, writer userManagementWriter) {
	users.RegisterUpdate(api, writer)
	users.RegisterActions(api, writer)
}

type operatorWriters struct {
	*users.UserWriter
	squads        *squads.Writer
	nodes         *membership.Queue
	notifications *webhooks.Queue
}

func newUserManagementWriter(pool *pgxpool.Pool, notify settings.Notifications, logger *slog.Logger) (*operatorWriters, error) {
	nodes, err := membership.NewQueue(pool, logger)
	if err != nil {
		return nil, fmt.Errorf("initialize node delivery: %w", err)
	}
	notifications, err := webhooks.NewQueue(pool, notify, logger)
	if err != nil {
		return nil, fmt.Errorf("initialize notifications: %w", err)
	}
	effects := userUpdateEffects{nodes: nodes, notifications: notifications, logger: logger}
	return &operatorWriters{UserWriter: users.NewUserWriter(pool, effects, kernel.SystemClock{}), squads: squads.NewWriter(pool, nodes), nodes: nodes, notifications: notifications}, nil
}
