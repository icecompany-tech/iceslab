package pathhealth

import "time"

// EntryGroup shares only the overload latch of one entry. It is owned by
// the same caller as its engines. Keep the group while any of its paths
// can receive new assignments, including when a path is replaced.
type EntryGroup struct {
	entry        string
	draining     bool
	overloadedAt time.Time
	lastManual   ManualDecision
	lastUpdate   time.Time
}

func NewEntryGroup(entry string) (*EntryGroup, error) {
	if !validLabel(entry) {
		return nil, ErrInvalid
	}
	return &EntryGroup{entry: entry}, nil
}

// NewPath binds an exact path to this entry's shared overload latch. Other
// path restrictions, observations and manual holds remain local.
func (g *EntryGroup) NewPath(path Path, policy Policy) (*Engine, error) {
	if g == nil || path.Entry != g.entry {
		return nil, ErrInvalid
	}
	e, err := New(path, policy)
	if err != nil {
		return nil, err
	}
	e.entry = g
	return e, nil
}

func (g *EntryGroup) overload(at time.Time) {
	if !g.draining || at.After(g.overloadedAt) {
		g.overloadedAt = at
	}
	g.draining = true
}
