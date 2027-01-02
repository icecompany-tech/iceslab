package app

import (
	"context"
	"fmt"
	"log/slog"

	journal "github.com/icecompany-tech/iceslab/apps/panel/internal/journal/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/topology/nodepolicies"
	"github.com/jackc/pgx/v5"
)

type policyEditEffects struct {
	hostDependencies
	logger *slog.Logger
}

func (d policyEditEffects) RecordNodePolicyAudit(ctx context.Context, tx pgx.Tx, event nodepolicies.Audit) error {
	actor, err := operatorAuditActor(ctx)
	if err != nil {
		return err
	}
	err = journal.NewWriter(tx, nil, kernel.SystemClock{}, d.logger).Record(ctx, journal.Entry{
		Action: event.Action, Actor: actor, Target: journal.Party{Kind: "node_policy", ID: event.ID, Label: event.Label}, Outcome: event.Outcome, Refusal: event.Refusal, Detail: event.Detail,
	})
	if err != nil {
		return fmt.Errorf("record node policy audit: %w", err)
	}
	return nil
}
