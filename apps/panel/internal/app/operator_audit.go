package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/access/tokens"
	journal "github.com/icecompany-tech/iceslab/apps/panel/internal/journal/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

func recordSettings(p Parts) func(context.Context, pgx.Tx, []string) error {
	return func(ctx context.Context, tx pgx.Tx, changed []string) error {
		actor, err := operatorAuditActor(ctx)
		if err != nil {
			return err
		}
		detail, err := json.Marshal(struct {
			Changed []string `json:"changed"`
		}{changed})
		if err != nil {
			return fmt.Errorf("encode changed setting names: %w", err)
		}
		return journal.NewWriter(tx, p.Redis, kernel.SystemClock{}, p.Logger).Record(ctx, journal.Entry{
			Action: "settings.update", Actor: actor, Target: journal.Party{Kind: "settings", Label: "panel settings"}, Outcome: "ok", Detail: detail,
		})
	}
}

func recordTokenChange(p Parts) tokens.Recorder {
	return func(ctx context.Context, tx pgx.Tx, event tokens.Audit) error {
		actor, err := operatorAuditActor(ctx)
		if err != nil {
			return err
		}
		detail, err := json.Marshal(event.Detail)
		if err != nil {
			return fmt.Errorf("encode API token audit detail: %w", err)
		}
		outcome := "ok"
		if event.Refusal != "" {
			outcome = "refused"
		}
		return journal.NewWriter(tx, p.Redis, kernel.SystemClock{}, p.Logger).Record(ctx, journal.Entry{
			Action: event.Action, Actor: actor, Target: journal.Party{Kind: "api_token", ID: event.ID, Label: event.Label}, Detail: detail, Outcome: outcome, Refusal: event.Refusal,
		})
	}
}

func operatorAuditActor(ctx context.Context) (journal.Party, error) {
	p, ok := kernel.ActingPrincipal(ctx)
	if !ok {
		return journal.Party{}, errors.New("missing authenticated operator")
	}
	var id *uuid.UUID
	if p.AdminID != "" {
		admin, err := uuid.Parse(p.AdminID)
		if err != nil {
			return journal.Party{}, fmt.Errorf("invalid operator identity: %w", err)
		}
		id = &admin
	}
	if p.Token != nil {
		return journal.Party{Kind: "api_token", ID: id, Label: "api token: " + p.Token.Name}, nil
	}
	if id == nil || p.AdminLabel == "" {
		return journal.Party{}, errors.New("missing authenticated administrator")
	}
	return journal.Party{Kind: "admin", ID: id, Label: p.AdminLabel}, nil
}
