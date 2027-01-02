package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/membership"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/users/orphan"
)

const membershipUsage = "usage: iceslab memberships migrate | memberships set <user UUID> <squad UUID>... | memberships set <user UUID> --all | memberships reconcile-cutover <cutover UUID> <user UUID> [<user UUID> ...]"

type membershipCommand struct {
	action       string
	user         uuid.UUID
	squads       []uuid.UUID
	cutoverID    uuid.UUID
	cutoverUsers []uuid.UUID
}

func parseMembership(args []string) (membershipCommand, error) {
	var cmd membershipCommand
	if len(args) == 2 && args[0] == "memberships" && args[1] == "migrate" {
		cmd.action = "migrate"
		return cmd, nil
	}
	if len(args) >= 2 && args[0] == "memberships" && args[1] == "reconcile-cutover" {
		if len(args) < 4 || len(args)-3 > orphan.MaxCutoverSubscribers {
			return cmd, errors.New(membershipUsage)
		}
		id, err := uuid.Parse(args[2])
		if err != nil || id == uuid.Nil {
			return cmd, errors.New("invalid cutover UUID")
		}
		cmd.action = "reconcile-cutover"
		cmd.cutoverID = id
		for _, raw := range args[3:] {
			user, err := uuid.Parse(raw)
			if err != nil || user == uuid.Nil {
				return cmd, errors.New("invalid cutover subscriber UUID")
			}
			cmd.cutoverUsers = append(cmd.cutoverUsers, user)
		}
		return cmd, nil
	}
	if len(args) < 4 || args[0] != "memberships" || args[1] != "set" {
		return cmd, errors.New(membershipUsage)
	}
	id, err := uuid.Parse(args[2])
	if err != nil || id == uuid.Nil {
		return cmd, errors.New("invalid user UUID")
	}
	cmd.action = "set"
	cmd.user = id
	if len(args) == 4 && args[3] == "--all" {
		return cmd, nil
	}
	for _, raw := range args[3:] {
		squad, err := uuid.Parse(raw)
		if err != nil || squad == uuid.Nil {
			return cmd, errors.New("invalid squad UUID")
		}
		cmd.squads = append(cmd.squads, squad)
	}
	return cmd, nil
}

func runMembership(ctx context.Context, args []string, out io.Writer, logger *slog.Logger) error {
	cmd, err := parseMembership(args)
	if err != nil {
		return err
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return errors.New("DATABASE_URL is required")
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return errors.New("invalid membership database configuration")
	}
	defer pool.Close()

	switch cmd.action {
	case "migrate":
		if err := membership.Migrate(ctx, pool, logger); err != nil {
			return errors.New("membership database migration failed")
		}
	case "reconcile-cutover":
		queue, err := membership.NewQueue(pool, logger)
		if err != nil {
			return errors.New("cannot initialize membership queue")
		}
		result, err := orphan.ReconcileCutover(ctx, pool, cmd.cutoverID, cmd.cutoverUsers, queue.EnqueueMembership)
		if err != nil {
			return errors.New("cutover reconciliation transaction failed")
		}
		if err := json.NewEncoder(out).Encode(result); err != nil {
			return fmt.Errorf("write committed cutover result: %w", err)
		}
	case "set":
		queue, err := membership.NewQueue(pool, logger)
		if err != nil {
			return errors.New("cannot initialize membership queue")
		}
		ids, err := users.NewMembershipWriter(pool, queue).ReplaceMembership(ctx, cmd.user, cmd.squads)
		if err != nil {
			for _, known := range []error{users.ErrMembershipUserNotFound, users.ErrMembershipSquadNotFound, users.ErrMembershipDuplicate} {
				if errors.Is(err, known) {
					return known
				}
			}
			return errors.New("membership transaction failed")
		}
		if err := json.NewEncoder(out).Encode(struct {
			SquadIDs []uuid.UUID `json:"squadIds"`
			Delivery string      `json:"delivery"`
		}{ids, "queued"}); err != nil {
			return fmt.Errorf("write committed membership result: %w", err)
		}
	}
	return nil
}
