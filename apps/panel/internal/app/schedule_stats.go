package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	fleet "github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract/statspoll"
	"github.com/jackc/pgx/v5"
)

func (r *standScheduleRuntime) breakMinute(id uuid.UUID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s := r.state[id]; s != nil {
		r.state[id] = s.WithoutMinute()
	}
}

func pollSample(n fleet.PollNode, p fleet.PollStats, started, finished time.Time) (statspoll.Sample, error) {
	s := statspoll.Sample{At: finished, StartedAt: started, FinishedAt: finished, MultiplierTenths: int(n.ConsumptionMultiplierTenths), Uptime: p.Uptime, TotalBytesIn: p.TotalBytesIn, TotalBytesOut: p.TotalBytesOut, Cumulative: p.Cumulative}
	for _, u := range p.Users {
		id, err := uuid.Parse(u.UserID)
		if err != nil {
			return statspoll.Sample{}, errors.New("invalid subscriber in node statistics")
		}
		s.Users = append(s.Users, statspoll.User{UserID: id, Protocol: u.Protocol, Engine: u.Engine, BytesIn: u.BytesIn, BytesOut: u.BytesOut, Cumulative: u.Cumulative})
	}
	for _, a := range p.Cores {
		s.Cores = append(s.Cores, statspoll.Core{Protocol: a.Protocol, Engine: a.Engine, BytesIn: a.BytesIn, BytesOut: a.BytesOut, Cumulative: a.Cumulative, NoData: a.NoData})
	}
	return s, nil
}

func (r *standScheduleRuntime) keepLingering(ctx context.Context, id uuid.UUID, reported *[]fleet.PollLingering, at time.Time) {
	if reported == nil {
		return
	}
	list := make([]fleet.PollLingering, 0, len(*reported))
	for _, x := range *reported {
		if x.Email != "" && x.Sessions > 0 {
			list = append(list, x)
		}
	}
	value, err := json.Marshal(struct {
		ObservedAt string                `json:"observedAt"`
		Users      []fleet.PollLingering `json:"users"`
	}{at.UTC().Format("2006-01-02T15:04:05.000Z"), list})
	if err == nil {
		err = r.redis.Set(ctx, "node:lingering:"+id.String(), value, 90*time.Second).Err()
	}
	if err != nil {
		r.logger.WarnContext(ctx, "unable to retain node session counts", "node", id)
	}
}

func (r *standScheduleRuntime) pollStats(ctx context.Context, n fleet.PollNode, slot time.Time) (out error) {
	claim, err := r.meter.Claim(ctx, n.ID, &slot)
	if err != nil {
		return fmt.Errorf("claim statistics poll: %w", err)
	}
	if claim == nil {
		return nil
	}
	defer func() {
		if out == nil {
			return
		}
		r.breakMinute(n.ID)
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if err := r.meter.Release(cleanup, *claim); err != nil {
			r.logger.WarnContext(cleanup, "unable to release statistics lease", "node", n.ID)
		}
	}()
	tr, err := fleet.NewInboundTransport(ctx, r.nodes, n.ID, n.Address)
	if err != nil {
		return fmt.Errorf("prepare statistics transport: %w", err)
	}
	defer tr.CloseIdleConnections()
	started := time.Now().UTC()
	p, observation, err := tr.PollStatsAfter(ctx, n.ID, claim.Previous)
	if err != nil {
		return fmt.Errorf("fetch node statistics: %w", err)
	}
	claim.Observation = observation
	finished := time.Now().UTC()
	r.keepLingering(ctx, n.ID, p.Lingering, finished)
	sample, err := pollSample(n, p, started, finished)
	if err != nil {
		return err
	}
	r.mu.Lock()
	previous := r.state[n.ID]
	r.mu.Unlock()
	if observation == uuid.Nil && previous == nil {
		for _, c := range p.Cores {
			if !c.Cumulative && (c.Engine == "hysteria" || c.Engine == "shadowsocks" || (c.Protocol == "shadowsocks" && c.Engine == "xray") || c.Engine == "amneziawg") {
				r.logger.WarnContext(ctx, "legacy delta statistics without delivery confirmation; upgrade the node agent", "node", n.ID)
				break
			}
		}
	}
	var next *statspoll.State
	err = pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var applyErr error
		next, applyErr = r.meter.Apply(ctx, tx, *claim, sample, previous)
		if applyErr != nil {
			return fmt.Errorf("apply node statistics: %w", applyErr)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("commit node statistics: %w", err)
	}
	if next != nil {
		r.mu.Lock()
		r.state[n.ID] = next
		r.mu.Unlock()
		if observation != uuid.Nil {
			if err := tr.ConfirmStats(ctx, n.ID, observation); err != nil {
				r.logger.WarnContext(ctx, "statistics confirmation deferred to next poll", "node", n.ID)
			}
		}
	}
	return nil
}
