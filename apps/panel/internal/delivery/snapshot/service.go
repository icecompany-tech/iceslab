package snapshot

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

// The sources are the Subscribers context's readers, called downwards; app wires
// them (03-domain.md, section 6, kind 1).
type userSource interface {
	SnapshotUsers(ctx context.Context) ([]contract.UserRecord, error)
}

type squadSource interface {
	SnapshotSquads(ctx context.Context) ([]contract.SquadRecord, error)
}

// Built is one build ready to hand out.
type Built struct {
	// Fingerprint names the content; `sub` sends back the one it holds and is
	// answered only when the content differs. A restart of `api` builds the same
	// fingerprint from the same data, so it does not send everything again.
	Fingerprint string
	BuiltAt     time.Time
	Users       int
	Squads      int
	// Body is the gzip stream.
	Body []byte
}

// Publisher keeps the latest build and wakes those waiting for a newer one.
type Publisher struct {
	users  userSource
	squads squadSource
	clock  kernel.Clock

	mu      sync.Mutex
	current *Built
	changed chan struct{}
}

// NewPublisher builds from the sources.
func NewPublisher(users userSource, squads squadSource, clock kernel.Clock) *Publisher {
	return &Publisher{users: users, squads: squads, clock: clock, changed: make(chan struct{})}
}

// Rebuild reads the sources and replaces the build when the content changed. It says
// whether it did.
func (p *Publisher) Rebuild(ctx context.Context) (bool, error) {
	users, err := p.users.SnapshotUsers(ctx)
	if err != nil {
		return false, fmt.Errorf("snapshot users: %w", err)
	}
	squads, err := p.squads.SnapshotSquads(ctx)
	if err != nil {
		return false, fmt.Errorf("snapshot squads: %w", err)
	}
	s := Snapshot{Format: FormatVersion, BuiltAt: p.clock.Now(), Users: users, Squads: squads}
	fp, err := Fingerprint(s)
	if err != nil {
		return false, err
	}
	p.mu.Lock()
	same := p.current != nil && p.current.Fingerprint == fp
	p.mu.Unlock()
	if same {
		return false, nil
	}
	body, err := Encode(s)
	if err != nil {
		return false, err
	}
	built := &Built{Fingerprint: fp, BuiltAt: s.BuiltAt, Users: len(users), Squads: len(squads), Body: body}
	p.mu.Lock()
	p.current = built
	close(p.changed)
	p.changed = make(chan struct{})
	p.mu.Unlock()
	return true, nil
}

// Current is the latest build, nil before the first.
func (p *Publisher) Current() *Built {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.current
}

// Await gives the latest build once its fingerprint differs from have, waiting for
// that at most until ctx ends. It says whether there is one to give.
func (p *Publisher) Await(ctx context.Context, have string) (*Built, bool) {
	for {
		p.mu.Lock()
		current, changed := p.current, p.changed
		p.mu.Unlock()
		if current != nil && current.Fingerprint != have {
			return current, true
		}
		select {
		case <-ctx.Done():
			return nil, false
		case <-changed:
		}
	}
}

// Run rebuilds every interval until ctx ends. Until C2 the old backend writes the
// data, so a change is found by looking (the seam «Сигнал изменений», 01-target.md:
// a timer up to 60 s); with C2 the events of the contexts below trigger it.
func (p *Publisher) Run(ctx context.Context, every time.Duration, onError func(error)) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		if _, err := p.Rebuild(ctx); err != nil && ctx.Err() == nil {
			onError(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
