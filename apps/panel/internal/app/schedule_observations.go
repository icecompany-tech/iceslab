package app

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	fleetcontract "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract/observations"
	subscriberscontract "github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/views/torrents"
	"github.com/jackc/pgx/v5"
)

func (r *standScheduleRuntime) pollTorrentObservations(ctx context.Context) error {
	policy, version, err := torrents.LoadPolicy(ctx, r.pool)
	if err != nil {
		return fmt.Errorf("load torrent observation policy: %w", err)
	}
	nodes, err := r.nodes.PollNodes(ctx)
	if err != nil {
		return fmt.Errorf("list torrent observation nodes: %w", err)
	}
	return runScheduledItems(ctx, nodes, func(ctx context.Context, n fleetcontract.PollNode) error {
		if n.Status == "disabled" || n.Status == "unreachable" {
			return nil
		}
		transport, err := fleetcontract.NewInboundTransport(ctx, r.nodes, n.ID, n.Address)
		if err != nil {
			return fmt.Errorf("open observation transport: %w", err)
		}
		observation, _, err := transport.PollTorrentObservations(ctx, n.ID, policy.Recording)
		transport.CloseIdleConnections()
		if err != nil {
			_ = observations.SetCoverage(ctx, r.redis, n.ID, false, false, false)
			return fmt.Errorf("poll torrent observations: %w", err)
		}
		if err := r.applyTorrentObservation(ctx, n.ID, observation, policy, version); err != nil {
			return err
		}
		if err := observations.SetCoverage(ctx, r.redis, n.ID, policy.Recording, observation.Reporting, observation.Complete); err != nil {
			return fmt.Errorf("update observation coverage: %w", err)
		}
		return nil
	})
}

func (r *standScheduleRuntime) applyTorrentObservation(ctx context.Context, nodeID uuid.UUID, report fleetcontract.TorrentObservation, policy torrents.Policy, version time.Time) error {
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		current, currentVersion, err := torrents.LoadPolicy(ctx, tx)
		if err != nil {
			return fmt.Errorf("reload torrent policy: %w", err)
		}
		if !currentVersion.Equal(version) {
			return nil
		}
		admissions, err := subscriberscontract.NodeAdmissionsInTx(ctx, tx, nodeID, time.Now().UTC())
		if err != nil {
			return fmt.Errorf("read torrent observation admissions: %w", err)
		}
		allowed := make(map[uuid.UUID]bool, len(admissions))
		for _, admission := range admissions {
			if len(admission.InboundIDs) > 0 {
				allowed[admission.UserID] = true
			}
		}
		samples := make([]observations.Sample, 0, len(report.Samples))
		for _, sample := range report.Samples {
			samples = append(samples, observations.Sample{ID: sample.ID, UserID: sample.UserID, At: time.Unix(sample.At, 0).UTC(), Attempts: int32(sample.Count)})
		}
		result, err := observations.Process(ctx, tx, nodeID, samples, allowed, observations.ProcessPolicy{Action: observations.Action(current.Action), Threshold: int64(current.Threshold), WindowHours: int32(current.WindowHours)}, time.Now().UTC())
		if err != nil {
			return fmt.Errorf("process torrent observations: %w", err)
		}
		if _, err := observations.ApplyEffects(ctx, tx, result, r.writers.UserWriter); err != nil {
			return fmt.Errorf("apply torrent effects: %w", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("apply observation transaction: %w", err)
	}
	return nil
}
