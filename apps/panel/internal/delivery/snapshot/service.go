package snapshot

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/kernel"
)

// Source reads users, their memberships and squad grants at one database snapshot.
type Source func(context.Context) (Snapshot, error)

// Built is one build ready to hand out.
type Built struct {
	// Fingerprint names the content; `sub` sends back the one it holds and is
	// answered only when the content differs. A restart of `api` builds the same
	// fingerprint from the same data, so it does not send everything again.
	Fingerprint string
	Format      int
	BuiltAt     time.Time
	Users       int
	Squads      int
	// Body is the gzip stream.
	Body []byte
}

// Publisher keeps the latest build and wakes those waiting for a newer one.
type Publisher struct {
	source   Source
	building chan struct{}
	refresh  chan struct{}
	started  atomic.Uint64 // serial number assigned before each source read
	clock    kernel.Clock

	mu        sync.Mutex
	current   *Built
	confirmed uint64    // successful read that confirmed current, guarded by mu
	checkedAt time.Time // last successful database read of current.Fingerprint
	changed   chan struct{}
}

// NewPublisher builds from the sources.
func NewPublisher(source Source, clock kernel.Clock) *Publisher {
	return &Publisher{source: source, clock: clock, building: make(chan struct{}, 1), refresh: make(chan struct{}, 1), changed: make(chan struct{})}
}

// RequestRefresh wakes the publisher after a committed edit. A change during
// a database read must still cause a subsequent read. Never block the writer.
func (p *Publisher) RequestRefresh() {
	select {
	case p.refresh <- struct{}{}:
	default:
	}
}

// Rebuild reads the sources and replaces the build when the content changed. It says
// whether it did.
func (p *Publisher) Rebuild(ctx context.Context) (bool, error) {
	if err := p.lockBuild(ctx); err != nil {
		return false, fmt.Errorf("acquire snapshot rebuild lock: %w", err)
	}
	defer p.unlockBuild()
	return p.rebuild(ctx)
}

func (p *Publisher) lockBuild(ctx context.Context) error {
	select {
	case p.building <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait for snapshot rebuild lock: %w", ctx.Err())
	}
}

func (p *Publisher) unlockBuild() { <-p.building }

// rebuild runs with the build lock held so each successful read supersedes the previous one.
func (p *Publisher) rebuild(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, fmt.Errorf("snapshot rebuild context: %w", err)
	}
	readID := p.started.Add(1)
	readAt := p.clock.Now()
	s, err := p.source(ctx)
	if err != nil {
		return false, fmt.Errorf("snapshot records: %w", err)
	}
	s.Format, s.BuiltAt = s.WireFormat(), readAt
	fp, err := Fingerprint(s)
	if err != nil {
		return false, err
	}
	p.mu.Lock()
	same := p.current != nil && p.current.Fingerprint == fp
	if same {
		p.confirmed = readID
		p.checkedAt = s.BuiltAt
	}
	p.mu.Unlock()
	if same {
		return false, nil
	}
	body, err := Encode(s)
	if err != nil {
		return false, err
	}
	built := &Built{Fingerprint: fp, Format: s.Format, BuiltAt: s.BuiltAt, Users: len(s.Users), Squads: len(s.Squads), Body: body}
	p.mu.Lock()
	p.current = built
	p.confirmed = readID
	p.checkedAt = s.BuiltAt
	close(p.changed)
	p.changed = make(chan struct{})
	p.mu.Unlock()
	return true, nil
}

// readAfter returns a build confirmed by a source read that began after the
// request arrived. Concurrent pollers share the same successful read.
func (p *Publisher) readAfter(ctx context.Context, barrier uint64) (*Built, time.Time, error) {
	if built, at := p.confirmedAfter(barrier); built != nil {
		return built, at, nil
	}
	if err := p.lockBuild(ctx); err != nil {
		return nil, time.Time{}, fmt.Errorf("acquire snapshot rebuild lock: %w", err)
	}
	defer p.unlockBuild()
	if built, at := p.confirmedAfter(barrier); built != nil {
		return built, at, nil
	}
	if _, err := p.rebuild(ctx); err != nil {
		return nil, time.Time{}, err
	}
	built, at := p.confirmedAfter(barrier)
	return built, at, nil
}

func (p *Publisher) confirmedAfter(barrier uint64) (*Built, time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.confirmed <= barrier {
		return nil, time.Time{}
	}
	return p.current, p.checkedAt
}

// Current is the latest build, nil before the first.
func (p *Publisher) Current() *Built {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.current
}

// confirmation pairs a fingerprint with the last successful source read.
func (p *Publisher) confirmation(fp string) (time.Time, int, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.current == nil || p.current.Fingerprint != fp {
		return time.Time{}, 0, false
	}
	return p.checkedAt, p.current.Format, true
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

// Run batches bursts of local edits without delaying the first edit indefinitely.
// The timer still picks up external writes and retries failed reads.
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
		case <-p.refresh:
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			case <-time.After(250 * time.Millisecond):
			}
			// Coalesce only before the read starts.
			select {
			case <-p.refresh:
			default:
			}
		}
	}
}
