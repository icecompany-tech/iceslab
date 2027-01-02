package xray

import (
	"bytes"
	"context"
	"io"
	"os"
	"sync/atomic"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core/subprocess"
)

type sourceFileStamp struct {
	info    os.FileInfo
	changed time.Time
}

func stampSourceFile(info os.FileInfo) (sourceFileStamp, bool) {
	if info == nil || !info.Mode().IsRegular() {
		return sourceFileStamp{}, false
	}
	changed, ok := sourceChangeTime(info)
	return sourceFileStamp{info, changed}, ok
}

func (s sourceFileStamp) matches(info os.FileInfo) bool {
	next, ok := stampSourceFile(info)
	return ok && s.info != nil && os.SameFile(s.info, next.info) &&
		s.changed.Equal(next.changed) && s.info.ModTime().Equal(next.info.ModTime()) &&
		s.info.Mode() == next.info.Mode() && s.info.Size() == next.info.Size()
}

type sourcePublication struct{ file sourceFileStamp }

// Verify both the opened inode and the current path. A callback can later
// name this publication without doing IO on the subprocess watcher.
func sealSourcePublication(path string, expected []byte) (*sourcePublication, error) {
	file, err := openSourcePublication(path)
	if err != nil {
		return nil, errSourceGate
	}
	defer file.Close()
	info, err := file.Stat()
	stamp, ok := stampSourceFile(info)
	if err != nil || !ok || info.Mode().Perm() != 0o600 || info.Size() != int64(len(expected)) {
		return nil, errSourceGate
	}
	raw, err := io.ReadAll(io.LimitReader(file, int64(len(expected))+1))
	if err != nil || !bytes.Equal(raw, expected) {
		return nil, errSourceGate
	}
	current, err := os.Lstat(path)
	if err != nil || !stamp.matches(current) {
		return nil, errSourceGate
	}
	return &sourcePublication{stamp}, nil
}

func (p *sourcePublication) matches(path string) bool {
	info, err := os.Lstat(path)
	return p != nil && err == nil && p.file.matches(info)
}

type sourceSupervisor struct {
	proc        *subprocess.Subprocess
	cancel      context.CancelFunc
	executable  sourceFileStamp
	publication atomic.Pointer[sourcePublication]
	respawn     atomic.Pointer[sourceRespawn]
}

type sourceRespawn struct{ publication *sourcePublication }

// Called by the subprocess at exec, not by the watcher before backoff.
// Only immutable stamps and atomics are read here; adapter locks are forbidden.
func (s *sourceSupervisor) checkSourceSpawn(ctx context.Context, configPath, binaryPath string) error {
	publication, ticket := s.publication.Load(), s.respawn.Load()
	if ctx.Err() != nil || publication == nil || ticket != nil && ticket.publication != publication ||
		!publication.matches(configPath) {
		return errSourceGate
	}
	binary, err := os.Stat(binaryPath)
	if err != nil || !s.executable.matches(binary) || !publication.matches(configPath) ||
		publication != s.publication.Load() || ticket != s.respawn.Load() || ctx.Err() != nil {
		return errSourceGate
	}
	return nil
}

type sourceGeneration struct {
	pid    int
	ticket *sourceRespawn
}

func (g sourceGeneration) current(s *sourceSupervisor, lifetime context.Context) bool {
	return g.pid > 0 && lifetime != nil && lifetime.Err() == nil && s.respawn.Load() == g.ticket &&
		s.proc.Running() && s.proc.PID() == g.pid && s.respawn.Load() == g.ticket
}

func (a *Adapter) startSourceSupervisor(d *sourceGateDrawing, cfg Config, lifetime context.Context, deadline time.Time) (*subprocess.Subprocess, error) {
	if !time.Now().Before(deadline) || lifetime.Err() != nil {
		return nil, errSourceGate
	}
	pub, err := sealSourcePublication(cfg.ConfigPath, d.published)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(cfg.BinaryPath)
	exe, ok := stampSourceFile(info)
	if err != nil || !ok {
		return nil, errSourceGate
	}
	if old := d.supervisor; old != nil {
		previous := old.publication.Load()
		if previous == nil || !previous.file.matches(pub.file.info) || !old.executable.matches(info) {
			return nil, errSourceGate
		}
	}
	runLifetime, cancel := context.WithCancel(lifetime)
	s := &sourceSupervisor{executable: exe, cancel: cancel}
	s.publication.Store(pub)
	child := a.processConfig(cfg.BinaryPath, cfg.ConfigPath, cfg.MemoryLimitBytes)
	child.BeforeSpawn = func(ctx context.Context) error {
		return s.checkSourceSpawn(ctx, cfg.ConfigPath, cfg.BinaryPath)
	}
	child.OnRestart = func(event subprocess.RestartEvent) {
		// The supervisor calls this before a retry, never after publishing its
		// new PID. Do not allow a retry during a live write to claim that file.
		published := s.publication.Load()
		s.respawn.Store(&sourceRespawn{publication: published})
		if published == nil {
			cancel()
		}
		a.recordRestart(event)
	}
	s.proc = subprocess.New(child)
	if err := s.proc.Start(runLifetime); err != nil {
		cancel()
		return nil, err
	}
	g := sourceGeneration{pid: s.proc.PID()}
	if !g.current(s, lifetime) || !pub.matches(cfg.ConfigPath) || !s.executableAt(g.pid) ||
		!g.current(s, lifetime) || !time.Now().Before(deadline) {
		cancel()
		_ = s.proc.Stop(lifetime)
		return nil, errSourceGate
	}
	d.supervisor, d.generation = s, g
	return s.proc, nil
}

// Approve a new PID only with a launch ticket for the unchanged publication,
// an owned readiness socket, and a successful API response on that generation.
func (d *sourceGateDrawing) confirmSourceGeneration(ctx context.Context, proc *subprocess.Subprocess, lifetime context.Context, deadline time.Time, cfg Config) (sourceGeneration, error) {
	s := d.supervisor
	if s == nil || s.proc != proc {
		return sourceGeneration{}, errSourceGate
	}
	proof := sourceGeneration{pid: proc.PID(), ticket: s.respawn.Load()}
	pub := s.publication.Load()
	matches := func() bool {
		return pub != nil && pub.matches(cfg.ConfigPath) && s.executableAt(proof.pid) &&
			time.Now().Before(deadline) && proof.current(s, lifetime)
	}
	if !matches() {
		return sourceGeneration{}, errSourceGate
	}
	established := proof == d.generation
	if !established && (proof.ticket == nil || proof.ticket == d.generation.ticket || proof.ticket.publication != pub) {
		return sourceGeneration{}, errSourceGate
	}

	until := time.Now().Add(apiCallTimeout)
	if deadline.Before(until) {
		until = deadline
	}
	readiness, cancel := context.WithDeadline(ctx, until)
	defer cancel()
	apiPort := cfg.Inbound.withDefaults().ApiPort
	retry := time.NewTicker(50 * time.Millisecond)
	defer retry.Stop()
	for matches() {
		if ownsSourceAPISocket(proof.pid, apiPort) && proof.current(s, lifetime) {
			if established && readiness.Err() == nil {
				return proof, nil
			}
			if _, err := queryOnlineEmails(readiness, cfg.RunCmd, cfg.BinaryPath, apiPort); err == nil &&
				readiness.Err() == nil && matches() && ownsSourceAPISocket(proof.pid, apiPort) && proof.current(s, lifetime) {
				d.generation = proof
				return proof, nil
			}
		}
		select {
		case <-readiness.Done():
			return sourceGeneration{}, errSourceGate
		case <-lifetime.Done():
			return sourceGeneration{}, errSourceGate
		case <-retry.C:
		}
	}
	return sourceGeneration{}, errSourceGate
}

func (d *sourceGateDrawing) publishSourceRoster(path string, blob []byte, lifetime context.Context, proof sourceGeneration, previous *sourcePublication) error {
	s := d.supervisor
	if !previous.matches(path) || !proof.current(s, lifetime) {
		return errSourceGate
	}
	if err := writeConfig(path, blob); err != nil {
		return err
	}
	pub, err := sealSourcePublication(path, blob)
	if err != nil || !proof.current(s, lifetime) {
		return errSourceGate
	}
	d.published = blob
	s.publication.Store(pub)
	if !proof.current(s, lifetime) {
		return errSourceGate
	}
	return nil
}
