// Package statspoll coordinates the accounting of one node observation.
package statspoll

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/metering/contract/statspoll/sqlcgen"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"maps"
	"math"
	"slices"
	"time"
)

type Writer struct{ pool *pgxpool.Pool }

func NewWriter(pool *pgxpool.Pool) *Writer { return &Writer{pool} }

type Claim struct {
	NodeID, Token uuid.UUID
	Previous      *uuid.UUID
	// Observation is stable across delivery attempts. Token only owns this lease.
	Observation uuid.UUID
	ScheduledAt *time.Time
}

func (c Claim) receipt() uuid.UUID {
	if c.Observation != uuid.Nil {
		return c.Observation
	}
	return c.Token // pre-ack agents
}

// Claim takes a bounded lease before a possibly destructive RPC. A nil result skips the RPC.
func (w *Writer) Claim(ctx context.Context, nodeID uuid.UUID, scheduledAt *time.Time) (*Claim, error) {
	c := Claim{NodeID: nodeID, Token: uuid.New()}
	if scheduledAt != nil {
		v := scheduledAt.UTC().Truncate(time.Millisecond)
		c.ScheduledAt = &v
	}
	prev, e := sqlcgen.New(w.pool).ClaimPoll(ctx, sqlcgen.ClaimPollParams{NodeID: nodeID, Token: &c.Token, Scheduled: c.ScheduledAt})
	if errors.Is(e, pgx.ErrNoRows) {
		return nil, nil
	}
	if e != nil {
		return nil, errors.New("claim node poll failed")
	}
	c.Previous = prev
	return &c, nil
}
func (w *Writer) Release(ctx context.Context, c Claim) error {
	if e := sqlcgen.New(w.pool).ReleasePoll(ctx, sqlcgen.ReleasePollParams{NodeID: c.NodeID, Token: &c.Token}); e != nil {
		return errors.New("release node poll failed")
	}
	return nil
}

// account runs only under the cursor lock; its writes and the receipt share the caller's commit.
func account(ctx context.Context, tx pgx.Tx, c Claim, write func() error) (bool, error) {
	q := sqlcgen.New(tx)
	_, e := q.OwnPoll(ctx, sqlcgen.OwnPollParams{NodeID: c.NodeID, Token: &c.Token})
	if errors.Is(e, pgx.ErrNoRows) {
		return false, nil
	}
	if e != nil {
		return false, errors.New("lock node poll failed")
	}
	if e = write(); e != nil {
		return false, e
	}
	receipt := c.receipt()
	n, e := q.FinishPoll(ctx, sqlcgen.FinishPollParams{Observation: &receipt, NodeID: c.NodeID, Token: &c.Token, Scheduled: c.ScheduledAt})
	if e != nil || n != 1 {
		return false, errors.New("store node poll receipt failed")
	}
	return true, nil
}

type amounts struct {
	used int64
	day  pair
}

func (w *Writer) Apply(ctx context.Context, tx pgx.Tx, c Claim, s Sample, previous *State) (*State, error) {
	var next *State
	ok, e := account(ctx, tx, c, func() error {
		q := sqlcgen.New(tx)
		p, err := restoreCounters(ctx, q, c, previous)
		if err != nil {
			return err
		}
		var prev *State
		prev, next = nextState(c, s, p)
		if err = applySample(ctx, q, c, s, prev, next); err != nil {
			return err
		}
		return saveCounters(ctx, q, c, next)
	})
	if !ok || e != nil {
		return nil, e
	}
	return next, nil
}
func applySample(ctx context.Context, q *sqlcgen.Queries, c Claim, s Sample, prev, next *State) error {
	if s.At.IsZero() || s.MultiplierTenths < 0 || s.MultiplierTenths > 1000 {
		return errors.New("invalid poll settings")
	}
	totals := map[key]pair{}
	byUser := map[uuid.UUID]amounts{}
	olds := map[uuid.UUID]bool{}
	// The per-user snapshots have no foreign key. Lock all reported parents
	// before reading any baseline, including the first cumulative observation
	// that bills nothing. Physical erasure takes the conflicting row lock.
	reported := make(map[uuid.UUID]bool, len(s.Users))
	tagged := false
	for _, u := range s.Users {
		reported[u.UserID] = false
		tagged = tagged || u.Cumulative != nil
	}
	// Older agents omitted false for delta users. If all cumulative cores
	// were idle, the only mode information left is in the per-core totals.
	var legacyDelta map[adapter]bool
	if s.Cumulative && !tagged && len(s.Cores) > 0 {
		legacyDelta = make(map[adapter]bool, len(s.Cores))
		for _, c := range s.Cores {
			if c.Protocol != "" && c.Engine != "" && !c.NoData {
				key := adapter{c.Protocol, c.Engine}
				// Conflicting reports retain the conservative cumulative fallback.
				previous, seen := legacyDelta[key]
				legacyDelta[key] = !c.Cumulative && (!seen || previous)
			}
		}
	}
	if len(reported) > 0 {
		ids := slices.SortedFunc(maps.Keys(reported), func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
		existing, e := q.LockTrafficParents(ctx, ids)
		if e != nil {
			return errors.New("lock traffic users failed")
		}
		for _, id := range existing {
			reported[id] = true
		}
	}
	var raw pair
	bill := func(id uuid.UUID, v pair) error {
		if v.in < 0 || v.out < 0 {
			return errors.New("negative adapter counter")
		}
		if v.in > 1<<40 || v.out > 1<<40 || v == (pair{}) {
			return nil
		}
		// Older delta-only agents derive their node totals from the user
		// rows. A missing local parent still contributes to that aggregate.
		if len(s.Cores) == 0 && !s.Cumulative {
			if e := add(&raw, v); e != nil {
				return e
			}
		}
		if !reported[id] {
			return nil
		}
		scale := func(n int64) int64 { return (n*int64(s.MultiplierTenths) + 5) / 10 }
		a := byUser[id]
		used := scale(v.in + v.out)
		if a.used > math.MaxInt64-used {
			return errors.New("billing overflow")
		}
		a.used += used
		if e := add(&a.day, pair{scale(v.in), scale(v.out)}); e != nil {
			return e
		}
		byUser[id] = a
		return nil
	}
	for _, u := range s.Users {
		v := pair{u.BytesIn, u.BytesOut}
		cumulative := u.Cumulative != nil && *u.Cumulative
		if !tagged {
			cumulative = !legacyDelta[adapter{u.Protocol, u.Engine}]
		}
		if s.Cumulative && cumulative {
			if !reported[u.UserID] {
				continue
			}
			a := adapter{}
			if u.Engine != "" {
				a = adapter{u.Protocol, u.Engine}
				olds[u.UserID] = true
			}
			if e := group(totals, key{u.UserID, a}, v); e != nil {
				return e
			}
		} else if e := bill(u.UserID, v); e != nil {
			return e
		}
	}
	for k, v := range totals {
		b, e := q.Baseline(ctx, sqlcgen.BaselineParams{NodeID: c.NodeID, UserID: k.user, Protocol: k.protocol, Engine: k.engine})
		if e == nil {
			if e = bill(k.user, delta(v, pair{b.CumIn, b.CumOut})); e != nil {
				return e
			}
		} else if !errors.Is(e, pgx.ErrNoRows) {
			return errors.New("read adapter baseline failed")
		}
		if e = q.SaveBaseline(ctx, sqlcgen.SaveBaselineParams{NodeID: c.NodeID, UserID: k.user, Protocol: k.protocol, Engine: k.engine, CumIn: v.in, CumOut: v.out}); e != nil {
			return errors.New("write adapter baseline failed")
		}
	}
	for id := range olds {
		if e := q.ForgetLegacy(ctx, sqlcgen.ForgetLegacyParams{NodeID: c.NodeID, UserID: id}); e != nil {
			return errors.New("clear legacy baseline failed")
		}
	}
	at := s.At.UTC().Truncate(time.Millisecond)
	ids := slices.SortedFunc(maps.Keys(byUser), func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	for _, id := range ids {
		a := byUser[id]
		if e := q.AddTraffic(ctx, sqlcgen.AddTrafficParams{UserID: id, NodeID: &c.NodeID, At: &at, Bytes: a.used}); e != nil {
			return errors.New("add user traffic failed")
		}
		if e := q.AddDaily(ctx, sqlcgen.AddDailyParams{NodeID: c.NodeID, UserID: id, Day: pgtype.Date{Time: at, Valid: true}, BytesIn: a.day.in, BytesOut: a.day.out}); e != nil {
			return errors.New("add daily traffic failed")
		}
	}
	n, e := s.node(prev, next, raw)
	if e != nil {
		return e
	}
	if n != (pair{}) {
		if e = q.AddHourly(ctx, sqlcgen.AddHourlyParams{NodeID: c.NodeID, Hour: at.Truncate(time.Hour), Upload: n.in, Download: n.out}); e != nil {
			return errors.New("add hourly traffic failed")
		}
	}
	m, seen, e := s.minutes(prev, next)
	if e != nil {
		return e
	}
	if seen {
		if e = q.AddMinute(ctx, sqlcgen.AddMinuteParams{NodeID: c.NodeID, Minute: s.FinishedAt.UTC().Truncate(time.Minute), Bytes: m}); e != nil {
			return errors.New("add minute traffic failed")
		}
	}
	return nil
}

// Only cumulative counters survive a scheduler restart. Minute windows require
// continuous observations and must start over after a gap.
type counterPair [2]int64

func (v *counterPair) UnmarshalJSON(data []byte) error {
	var values []*int64
	if json.Unmarshal(data, &values) != nil || len(values) != 2 || values[0] == nil || values[1] == nil || *values[0] < 0 || *values[1] < 0 {
		return errors.New("invalid counter pair")
	}
	*v = counterPair{*values[0], *values[1]}
	return nil
}

type counterSnapshot struct {
	Cores map[string]map[string]counterPair `json:"cores,omitempty"`
	Total *counterPair                      `json:"total,omitempty"`
}

func restoreCounters(ctx context.Context, q *sqlcgen.Queries, c Claim, p *State) (*State, error) {
	if c.Previous == nil || (p != nil && p.id == *c.Previous) {
		return p, nil
	}
	data, err := q.NodeCounters(ctx, sqlcgen.NodeCountersParams{NodeID: c.NodeID, ObservationID: *c.Previous})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("read node counter snapshot failed")
	}
	return decodeCounters(*c.Previous, data)
}

func decodeCounters(id uuid.UUID, data []byte) (*State, error) {
	var snap counterSnapshot
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&snap) != nil || (len(snap.Cores) == 0 && snap.Total == nil) {
		return nil, errors.New("invalid node counter snapshot")
	}
	state := &State{id: id, cores: map[adapter]pair{}}
	for protocol, engines := range snap.Cores {
		if len(engines) == 0 {
			return nil, errors.New("empty node counter group")
		}
		for engine, v := range engines {
			state.cores[adapter{protocol, engine}] = pair{v[0], v[1]}
		}
	}
	if v := snap.Total; v != nil {
		state.total = &pair{v[0], v[1]}
	}
	return state, nil
}

func saveCounters(ctx context.Context, q *sqlcgen.Queries, c Claim, next *State) error {
	if len(next.cores) == 0 && next.total == nil {
		return nil
	}
	snap := counterSnapshot{Cores: make(map[string]map[string]counterPair)}
	for k, v := range next.cores {
		if snap.Cores[k.protocol] == nil {
			snap.Cores[k.protocol] = make(map[string]counterPair)
		}
		snap.Cores[k.protocol][k.engine] = counterPair{v.in, v.out}
	}
	if v := next.total; v != nil {
		snap.Total = &counterPair{v.in, v.out}
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return errors.New("encode node counter snapshot failed")
	}
	if err = q.SaveNodeCounters(ctx, sqlcgen.SaveNodeCountersParams{NodeID: c.NodeID, ObservationID: next.id, Counters: data}); err != nil {
		return errors.New("save node counter snapshot failed")
	}
	return nil
}

func (w *Writer) PruneCounters(ctx context.Context) error {
	if err := sqlcgen.New(w.pool).PruneOrphanNodeCounters(ctx); err != nil {
		return errors.New("prune node counters failed")
	}
	return nil
}
