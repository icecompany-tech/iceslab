package statspoll

import (
	"errors"
	"maps"
	"math"
	"time"

	"github.com/google/uuid"
)

type User struct {
	UserID            uuid.UUID
	Protocol, Engine  string
	BytesIn, BytesOut int64
	Cumulative        *bool
}
type Core struct {
	Protocol, Engine   string
	BytesIn, BytesOut  int64
	Cumulative, NoData bool
}
type Sample struct {
	At, StartedAt, FinishedAt           time.Time
	MultiplierTenths                    int
	Uptime, TotalBytesIn, TotalBytesOut int64
	Cumulative                          bool
	Users                               []User
	Cores                               []Core
}
type pair struct{ in, out int64 }
type adapter struct{ protocol, engine string }
type key struct {
	user uuid.UUID
	adapter
}
type State struct {
	id         uuid.UUID
	cores      map[adapter]pair
	total      *pair
	minute     map[key]pair
	start, end time.Time
	uptime     int64
}

func (s *State) WithoutMinute() *State {
	if s == nil {
		return nil
	}
	v := *s
	v.minute = nil
	return &v
}
func delta(v, p pair) pair { return pair{max(v.in-p.in, 0), max(v.out-p.out, 0)} }
func add(p *pair, v pair) error {
	if v.in < 0 || v.out < 0 || p.in > math.MaxInt64-v.in || p.out > math.MaxInt64-v.out {
		return errors.New("counter out of range")
	}
	p.in += v.in
	p.out += v.out
	return nil
}
func group(m map[key]pair, k key, v pair) error {
	cur := m[k]
	if err := add(&cur, v); err != nil {
		return err
	}
	m[k] = cur
	return nil
}
func (s Sample) node(prev *State, next *State, raw pair) (pair, error) {
	if len(s.Cores) > 0 {
		raw = pair{}
		for _, c := range s.Cores {
			if c.NoData {
				continue
			}
			v := pair{c.BytesIn, c.BytesOut}
			if v.in < 0 || v.out < 0 {
				return raw, errors.New("invalid core counter")
			}
			k := adapter{c.Protocol, c.Engine}
			// mtg exposes Prometheus counters even on agents that omit
			// the cumulative flag for its node-wide totals.
			if c.Cumulative || (c.Protocol == "mtproto" && c.Engine == "mtproto") {
				next.cores[k] = v
				p, ok := prev.cores[k]
				if !ok {
					continue
				}
				v = delta(v, p)
			}
			if e := add(&raw, v); e != nil {
				return raw, e
			}
		}
		return raw, nil
	}
	if s.Cumulative || raw == (pair{}) {
		v := pair{s.TotalBytesIn, s.TotalBytesOut}
		if v.in < 0 || v.out < 0 {
			return raw, errors.New("invalid node total")
		}
		if v != (pair{}) {
			next.total = &v
			if prev.total != nil {
				return delta(v, *prev.total), nil
			}
			if s.Cumulative {
				return pair{}, nil
			}
			return v, nil
		}
	}
	return raw, nil
}
func (s Sample) minutes(prev, next *State) (int64, bool, error) {
	supported := map[adapter]bool{}
	for _, c := range s.Cores {
		if (c.Engine == "xray" || c.Engine == "singbox") && c.Cumulative && !c.NoData {
			supported[adapter{c.Protocol, c.Engine}] = true
		}
	}
	for _, u := range s.Users {
		a := adapter{u.Protocol, u.Engine}
		if u.Cumulative != nil && *u.Cumulative && supported[a] && u.BytesIn >= 0 && u.BytesOut >= 0 && u.BytesIn < 1<<53 && u.BytesOut < 1<<53 {
			if e := group(next.minute, key{u.UserID, a}, pair{u.BytesIn, u.BytesOut}); e != nil {
				return 0, false, e
			}
		}
	}
	elapsed := s.StartedAt.Sub(prev.start).Seconds()
	du := float64(s.Uptime) - float64(prev.uptime)
	if prev.minute == nil || s.StartedAt.Before(prev.end) || s.FinishedAt.Sub(prev.start) > 45*time.Second || du <= 0 || math.Abs(du-elapsed) > 3 {
		return 0, false, nil
	}
	var total pair
	seen := false
	for k, v := range next.minute {
		if p, ok := prev.minute[k]; ok && v.in >= p.in && v.out >= p.out {
			seen = true
			if e := add(&total, delta(v, p)); e != nil {
				return 0, false, e
			}
		}
	}
	if total.in > math.MaxInt64-total.out {
		return 0, false, errors.New("minute overflow")
	}
	return total.in + total.out, seen, nil
}
func nextState(c Claim, s Sample, p *State) (*State, *State) {
	if p == nil || c.Previous == nil || *c.Previous != p.id {
		p = &State{cores: map[adapter]pair{}}
	}
	return p, &State{id: c.receipt(), total: p.total, cores: maps.Clone(p.cores), minute: map[key]pair{}, start: s.StartedAt, end: s.FinishedAt, uptime: s.Uptime}
}
