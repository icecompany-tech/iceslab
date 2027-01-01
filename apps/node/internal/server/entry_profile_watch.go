package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

// A base push has no continuing ownership channel. It may carry
// the unused profile outbounds and the trap, but no profile grants.
func unguardedProfilePush(req dto.ApplyInboundsRequest) bool {
	if req.Chain == nil || req.Chain.UserCore == nil || req.Chain.UserCore.Engine != "xray" {
		return false
	}
	var cfg struct {
		RoutingRules []struct{ OutboundTag string }
	}
	if json.Unmarshal(req.Chain.UserCore.Fragments, &cfg) != nil {
		return true
	}
	for _, rule := range cfg.RoutingRules {
		if strings.HasPrefix(rule.OutboundTag, "cascade-link-out-chain-d") && strings.Contains(rule.OutboundTag, "-p") {
			return true
		}
	}
	return false
}

// Even when durable staging returns an error, rename may have
// succeeded. Stop the still-armed router if its ownership is uncertain.
func (s *Server) checkProfileOwner(ctx context.Context, engine entryRouter) {
	current := s.profileWatch
	if current == nil {
		return
	}
	st, e := s.storedEntryOwner()
	if e == nil && st != nil && st.Entry.Watched && st.Entry.Revision == current.revision {
		return
	}
	s.replaceProfileWatch(nil, nil)
	s.confirmed.Store(nil)
	_ = interruptProfile(ctx, engine)
}

type interruptedRouter interface {
	InterruptEntry(context.Context) error
	RestartClosedEntry(context.Context, json.RawMessage, json.RawMessage) error
}

func interruptProfile(ctx context.Context, engine entryRouter) error {
	if router, ok := engine.(interruptedRouter); ok {
		return router.InterruptEntry(ctx)
	}
	return engine.Stop(ctx)
}

// Only an authenticated, revision-bound POST can arm a profile. Pulses
// confirm continuity of that one session. They never install a drawing.
type profileResponse struct {
	http.ResponseWriter
	revision     int64
	acknowledged bool
	mu           sync.Mutex
	engine       entryRouter
	interrupted  bool
}

// Replace only while holding pushMu. Cancellation and supersession
// synchronize with the independent watchdog, never with its timer.
func (s *Server) replaceProfileWatch(next *profileResponse, engine entryRouter) {
	if prev := s.profileWatch; prev != nil && prev != next {
		prev.disarm()
	}
	if next != nil && s.profileWatch != next {
		next.engine = engine
	}
	s.profileWatch = next
}

// Wait for a concurrent watchdog stop before deciding that the live
// narrowing succeeded. A late timer must not kill the recovered core.
func (p *profileResponse) disarm() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.engine = nil
	return p.interrupted
}

func (p *profileResponse) live() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.engine != nil
}

func (p *profileResponse) stopStalled() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.engine == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	p.interrupted = interruptProfile(ctx, p.engine) == nil
	p.engine = nil
}

func (s *Server) handleWatchedProfile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || r.URL.RawQuery != "" {
		writeError(w, 400, "INVALID_BODY", "invalid control stream")
		return
	}
	ctrl := http.NewResponseController(w)
	if ctrl.EnableFullDuplex() != nil || ctrl.SetReadDeadline(time.Now().Add(10*time.Second)) != nil {
		entryUnavailable(w)
		return
	}
	b := bufio.NewReaderSize(r.Body, maxRequestBodyBytes+1)
	line, err := b.ReadSlice('\n')
	if err != nil || len(line) > maxRequestBodyBytes+1 {
		writeError(w, 400, "INVALID_BODY", "invalid command frame")
		return
	}
	if ctrl.SetReadDeadline(time.Time{}) != nil {
		entryUnavailable(w)
		return
	}
	q := r.Clone(r.Context())
	q.Body = io.NopCloser(bytes.NewReader(line[:len(line)-1]))
	session := &profileResponse{ResponseWriter: w}
	defer func() {
		if session.revision != 0 {
			s.endProfileWatch(session)
		}
	}()
	s.handleEntryUser(session, q)
	if !session.acknowledged {
		return
	}
	for {
		deadline := time.Now().Add(5 * time.Second)
		if ctrl.SetReadDeadline(deadline) != nil || ctrl.SetWriteDeadline(deadline) != nil || ctrl.Flush() != nil {
			return
		}
		v, e := b.ReadByte()
		if e != nil || v != '.' || r.Context().Err() != nil {
			return
		}
		if !session.live() {
			return
		}
		if _, e = w.Write([]byte{'.'}); e != nil {
			return
		}
	}
}

// Keep the terminal trap, even for tags whose granting rule disappeared.
// The ordinary direction and its credentials must keep serving.
func (d entryDrawing) withoutProfiles() (entryDrawing, bool) {
	if d.Mode != dto.PolicyDrawingHandover || !d.closes(d) {
		return entryDrawing{}, false
	}
	next := d
	next.RoutingRules = nil
	for _, raw := range d.RoutingRules {
		var rule struct{ OutboundTag string }
		if json.Unmarshal(raw, &rule) != nil {
			return entryDrawing{}, false
		}
		if strings.HasPrefix(rule.OutboundTag, "cascade-link-out-chain-d") && strings.Contains(rule.OutboundTag, "-p") {
			continue
		}
		next.RoutingRules = append(next.RoutingRules, raw)
	}
	return next, len(next.RoutingRules) < len(d.RoutingRules) && next.closes(d)
}

// A watch is process-local. On boot persist the reduced drawing before
// reloading anything. A fresh membership revision can reopen a profile.
func detachProfiles(st storeFile) (storeFile, json.RawMessage, error) {
	d, fr, err := drawingFromStore(st, "xray@xray", dto.PolicyDrawingHandover)
	if err != nil {
		return st, nil, err
	}
	next, ok := d.withoutProfiles()
	if !ok || st.Entry == nil || !st.Entry.Watched {
		return st, nil, errors.New("unverified profile guard")
	}
	obj, e := entryObject(fr)
	if e != nil {
		return st, nil, e
	}
	obj["routingRules"], e = json.Marshal(next.RoutingRules)
	if e != nil {
		return st, nil, e
	}
	raw, e := json.Marshal(obj)
	if e != nil {
		return st, nil, e
	}
	chain := *st.Chain
	uc := *chain.UserCore
	uc.Fragments = raw
	chain.UserCore = &uc
	st.Chain = &chain
	f := *st.Entry
	f.Watched = false
	f.Interrupted = true
	st.Entry = &f
	return st, raw, nil
}

func restartInterrupted(ctx context.Context, router interruptedRouter, engine entryRouter, raw, policy json.RawMessage) bool {
	if ctx.Err() != nil || router.RestartClosedEntry(ctx, raw, policy) != nil {
		return false
	}
	if _, _, ok := engine.EntryDrawingProof(raw, policy, false); ok {
		return true
	}
	stop, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = router.InterruptEntry(stop)
	return false
}

// Retry a transient launch failure only while the same closed revision
// owns the entry. Never rebuild from an older or unverified snapshot.
func (s *Server) retryInterrupted(ctx context.Context, router interruptedRouter, engine entryRouter, owner string, raw, policy json.RawMessage) {
	for delay := time.Second; ; delay = min(2*delay, 30*time.Second) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		s.pushMu.Lock()
		st, err := s.storedEntryOwner()
		if ctx.Err() != nil || s.profileWatch != nil || err != nil || st == nil || !st.Entry.Interrupted || st.Entry.Watched || owner == "" || entryDigest(*st) != owner {
			s.pushMu.Unlock()
			return
		}
		ok := restartInterrupted(ctx, router, engine, raw, policy)
		s.pushMu.Unlock()
		if ok {
			return
		}
	}
}

func (s *Server) endProfileWatch(session *profileResponse) {
	// A full push may occupy pushMu for minutes. Bound the wait for
	// narrowing, including a stuck renderer, independently of that lock.
	timer := time.AfterFunc(3*time.Second, session.stopStalled)
	defer timer.Stop()
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	if s.profileWatch != session {
		return
	}
	defer s.replaceProfileWatch(nil, nil)
	st, err := s.storedEntryOwner()
	// Pointer identity under pushMu, not the revision read from disk,
	// decides supersession. A failed directory sync may have exposed
	// a new pending file without ever replacing the active watch.
	if err == nil && (st == nil || st.Entry.Revision != session.revision || !st.Entry.Watched) {
		err = errors.New("active profile owner does not match disk")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, a := range s.cfg.Adapters {
		if a.Name() != "xray" || a.Engine() != "xray" {
			continue
		}
		engine, ok := a.(entryRouter)
		if !ok {
			continue
		}
		s.confirmed.Store(nil)
		if err == nil {
			next, raw, e := detachProfiles(*st)
			if e == nil {
				policy := blockFor("xray@xray", next.Policy, next.PolicyByCore)
				stage := func() error { return writeStored(s.cfg.InboundsStorePath, next) }
				var applied bool
				if e = engine.ApplyEntryDrawing(ctx, raw, policy, stage); e == nil {
					_, _, applied = engine.EntryDrawingProof(raw, policy, false)
				}
				if session.disarm() {
					// The watchdog may have stopped Xray before the live
					// operation reached its durable callback, or after proof.
					router, ok := engine.(interruptedRouter)
					if ok && stage() == nil && s.profileLifetime != nil {
						if !restartInterrupted(s.profileLifetime, router, engine, raw, policy) && s.profileLifetime.Err() == nil {
							go s.retryInterrupted(s.profileLifetime, router, engine, entryDigest(next), raw, policy)
						}
						return
					}
					applied = false
				}
				if applied {
					return
				}
			}
		}
		// Never leave a wider profile serving if the closed drawing failed.
		_ = interruptProfile(ctx, engine)
		return
	}
}
