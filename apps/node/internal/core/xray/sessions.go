package xray

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strconv"
	"time"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core/subprocess"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

type sessionTicket struct {
	value string
	pid   int
	until time.Time
}

var errSessionsUnavailable = errors.New("live Xray observations unavailable")

func (a *Adapter) onlineAddresses(ctx context.Context, email string) (map[string]json.Number, error) {
	a.mu.Lock()
	cfg := a.cfg
	a.mu.Unlock()
	port := cfg.Inbound.withDefaults().ApiPort
	raw, err := cfg.RunCmd(ctx, cfg.BinaryPath, "api", "statsonlineiplist", "-server", fmt.Sprintf("127.0.0.1:%d", port), "-email", email)
	if err != nil {
		return nil, errSessionsUnavailable
	}
	var resp struct {
		IPs map[string]json.Number `json:"ips"`
	}
	if err = json.Unmarshal(raw, &resp); err != nil {
		return nil, errSessionsUnavailable
	}
	return resp.IPs, nil
}

func (a *Adapter) SessionSourceConfigured() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg.BinaryPath != "" && (a.proc != nil || len(a.inbounds) > 0 || a.cfg.Inbound.RealityPrivateKey != "")
}

func (a *Adapter) LiveSessions(ctx context.Context) (dto.LiveSessions, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	a.mu.Lock()
	cfg, proc := a.cfg, a.proc
	held := make(map[string]bool, len(a.users))
	for id, user := range a.users {
		held[id] = true
		if user.Login != "" {
			held[user.Login] = true
		}
	}
	a.mu.Unlock()
	out := dto.LiveSessions{Rows: []dto.LiveAddress{}, Complete: true}
	if cfg.BinaryPath == "" || proc == nil || !proc.Running() {
		return out, errSessionsUnavailable
	}
	pid := proc.PID()
	emails, err := queryOnlineEmails(ctx, cfg.RunCmd, cfg.BinaryPath, cfg.Inbound.withDefaults().ApiPort)
	if err != nil {
		return out, errSessionsUnavailable
	}
	sort.Strings(emails)
	for _, email := range emails {
		if ctx.Err() != nil {
			out.Complete = false
			break
		}
		ips, err := a.onlineAddresses(ctx, email)
		if err != nil {
			out.Complete = false
			continue
		}
		for address, stamp := range ips {
			ts, err := strconv.ParseInt(string(stamp), 10, 64)
			if _, ipErr := netip.ParseAddr(address); ipErr != nil || err != nil {
				out.Complete = false
				continue
			}
			out.Rows = append(out.Rows, dto.LiveAddress{Email: email, Address: address, LastSeen: ts, Removed: !held[email]})
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.proc != proc || proc.PID() != pid || !proc.Running() {
		return out, errSessionsUnavailable
	}
	if a.sessionTicket.pid != pid || !time.Now().Before(a.sessionTicket.until) {
		var bytes [24]byte
		if _, err := rand.Read(bytes[:]); err != nil {
			return out, err
		}
		a.sessionTicket = sessionTicket{hex.EncodeToString(bytes[:]), pid, time.Now().Add(2 * time.Minute)}
	}
	out.Ticket = a.sessionTicket.value
	return out, nil
}

// Restart only the selected Xray process after rechecking the address and process identity.
func (a *Adapter) RestartSessions(ctx context.Context, req dto.RestartSessions) (bool, error) {
	a.restartMu.Lock()
	defer a.restartMu.Unlock()
	a.mu.Lock()
	proc, ticket, lifetime := a.proc, a.sessionTicket, a.procLifetime
	var sourceDeadline time.Time
	if a.sourceClock != nil {
		sourceDeadline = a.sourceClock.deadline
	}
	a.mu.Unlock()
	if req.Scope != "all-xray-connections" || req.Engine != "xray" || proc == nil || lifetime == nil || !proc.Running() ||
		ticket.value == "" || req.Ticket != ticket.value || ticket.pid != proc.PID() || !time.Now().Before(ticket.until) {
		return false, nil
	}
	check, cancel := context.WithTimeout(ctx, 3*time.Second)
	ips, err := a.onlineAddresses(check, req.Email)
	cancel()
	if err != nil {
		return false, err
	}
	if _, ok := ips[req.Address]; !ok {
		return false, nil
	}
	a.mu.Lock()
	a.sessionTicket = sessionTicket{}
	cfg := a.cfg
	a.mu.Unlock()
	// The committed drawing keeps its original lifetime on both an operator
	// restart and a watchdog restart. A session ticket cannot extend it.
	if err := context.Cause(lifetime); err != nil {
		return false, err
	}
	// Keep the drawing and its relay ports reserved across Stop and Start.
	// Stop itself waits for Wait; mu must remain available to its observer.
	a.entryLaunchMu.Lock()
	a.mu.Lock()
	current := a.proc == proc
	a.mu.Unlock()
	if a.entryHalted || !current || proc.PID() != ticket.pid || !proc.Running() {
		a.entryLaunchMu.Unlock()
		return false, nil
	}
	gates := a.sourceGates
	var supervisor *sourceSupervisor
	var generation sourceGeneration
	if gates != nil {
		generation, err = gates.confirmSourceGeneration(ctx, proc, lifetime, sourceDeadline, cfg)
		if err != nil || generation.pid != ticket.pid {
			a.entryLaunchMu.Unlock()
			return false, errSourceGate
		}
	}
	stopErr := proc.Stop(ctx)
	if gates == nil {
		err = proc.Start(lifetime)
	} else {
		// Give the explicit start a fresh supervisor identity so a late
		// callback from the stopped supervisor cannot attest the new child.
		var replacement *subprocess.Subprocess
		gates.supervisor.cancel()
		replacement, err = a.startSourceSupervisor(gates, cfg, lifetime, sourceDeadline)
		if err == nil {
			a.mu.Lock()
			if a.torrentProcess == proc {
				a.torrentProcess = replacement
			}
			a.proc = replacement
			a.mu.Unlock()
			proc, supervisor, generation = replacement, gates.supervisor, gates.generation
		} else {
			err = errors.Join(err, a.stopLocked(ctx))
		}
	}
	a.entryLaunchMu.Unlock()
	if err != nil {
		if ended := context.Cause(lifetime); ended != nil {
			return false, ended
		}
		return false, fmt.Errorf("Xray failed to restart")
	}
	if stopErr != nil {
		return false, fmt.Errorf("Xray was force-stopped before restarting")
	}
	probe, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	for {
		if err := context.Cause(lifetime); err != nil {
			return false, err
		}
		apiPort := cfg.Inbound.withDefaults().ApiPort
		if supervisor != nil && (!time.Now().Before(sourceDeadline) || !generation.current(supervisor, lifetime)) {
			return false, fmt.Errorf("Xray process changed before readiness confirmation")
		}
		if supervisor == nil || ownsSourceAPISocket(generation.pid, apiPort) {
			if _, err := queryOnlineEmails(probe, cfg.RunCmd, cfg.BinaryPath, apiPort); err == nil &&
				lifetime.Err() == nil && proc.Running() &&
				(supervisor == nil || time.Now().Before(sourceDeadline) && generation.current(supervisor, lifetime) &&
					supervisor.publication.Load().matches(cfg.ConfigPath) && ownsSourceAPISocket(generation.pid, apiPort)) {
				return true, nil
			}
		}
		select {
		case <-probe.Done():
			return false, fmt.Errorf("Xray readiness unconfirmed")
		case <-time.After(100 * time.Millisecond):
		}
	}
}
