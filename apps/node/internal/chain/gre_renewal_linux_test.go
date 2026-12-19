package chain

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

type renewalNFT struct {
	manager   *GREManager
	gate      *GREKernelGate
	name      string
	owner     string
	batch     string
	writes    int
	loseReply bool
}

func (f *renewalNFT) run(_ context.Context, input string, args ...string) ([]byte, error) {
	switch strings.Join(args, " ") {
	case "-j list tables":
		if f.name == "" {
			return []byte(`{"nftables":[]}`), nil
		}
		return fmt.Appendf(nil, `{"nftables":[{"table":{"family":"inet","name":%q}}]}`, f.name), nil
	case "-j list table inet " + f.name:
		return fmt.Appendf(nil, `{"nftables":[{"table":{"family":"inet","name":%q,"comment":%q}}]}`, f.name, f.owner), nil
	case "get element inet " + f.name + " lease { " + f.gate.spec.InnerPeer.String() + " }":
		if !strings.Contains(f.batch, "@lease") {
			return nil, errors.New("lease element absent")
		}
		return nil, nil
	case "-f -":
		state, err := f.manager.load()
		if err != nil {
			return nil, err
		}
		f.name, f.owner = f.gate.tableIdentity(state)
		f.batch, f.writes = input, f.writes+1
		if f.loseReply {
			f.loseReply = false
			return nil, errors.New("synthetic commit response lost")
		}
		return nil, nil
	default:
		return nil, errors.New("unexpected nft command")
	}
}

func renewalFixture(t *testing.T) (*GRECoordinator, *renewalNFT, GRERenewal, time.Time) {
	t.Helper()
	cfg, _, spec := greBoundFixture(t)
	m := newTestGRE(t, cfg)
	gate, err := NewGREKernelGate(m, spec)
	if err != nil {
		t.Fatal(err)
	}
	nft := &renewalNFT{manager: m, gate: gate}
	gate.run = nft.run
	c, err := NewGRECoordinator(m, gate)
	if err != nil {
		t.Fatal(err)
	}
	old := GREAttempt{ID: uuid.New(), LocalNode: uuid.New(), PeerNode: uuid.New(), PeerGeneration: uuid.New(), Revision: 10,
		Spec: spec, ValidUntil: time.Now().UTC().Truncate(time.Second).Add(12 * time.Second)}
	if err := c.Prepare(t.Context(), old); err != nil {
		t.Fatal(err)
	}
	local, err := c.Probe(t.Context(), old.ID, old.Revision, confirmRenewal)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Activate(t.Context(), local, confirmRenewal); err != nil {
		t.Fatal(err)
	}
	next := old
	next.ID, next.Revision, next.ValidUntil = uuid.New(), old.Revision+1, old.ValidUntil.Add(10*time.Second)
	return c, nft, GRERenewal{Attempt: next, PredecessorID: old.ID, PredecessorRevision: old.Revision}, old.ValidUntil
}

func confirmRenewal(_ context.Context, a GREAttempt, phase GREPhase) (GREProof, error) {
	return greMirror(a, phase, a.ValidUntil), nil
}

func TestGRERenewalStagesWithoutTouchingTheLeaseAndPromotesOnce(t *testing.T) {
	c, nft, next, oldUntil := renewalFixture(t)
	ctx := t.Context()
	writes, batch := nft.writes, nft.batch
	if _, err := c.StageRenewal(ctx, next); err != nil {
		t.Fatal(err)
	}
	if _, err := c.StageRenewal(ctx, next); err != nil || nft.writes != writes || nft.batch != batch {
		t.Fatalf("stage or replay changed forwarding: %v", err)
	}
	altered := next
	altered.Attempt.ValidUntil = altered.Attempt.ValidUntil.Add(time.Second)
	if _, err := c.StageRenewal(ctx, altered); !errors.Is(err, ErrGREConflict) {
		t.Fatalf("same revision changed its deadline: %v", err)
	}
	if err := c.Withdraw(ctx, next.Attempt.Spec.LinkID, next.Attempt.Revision); !errors.Is(err, ErrGREStale) || nft.writes != writes {
		t.Fatalf("candidate revision fenced its incumbent: %v", err)
	}
	if _, err := c.ProbeRenewal(ctx, next, confirmRenewal); err != nil || nft.writes != writes || nft.batch != batch {
		t.Fatalf("probing modified forwarding: %v", err)
	}
	badPeer := func(_ context.Context, a GREAttempt, phase GREPhase) (GREProof, error) {
		proof := greMirror(a, phase, a.ValidUntil)
		proof.Generation = uuid.New()
		return proof, nil
	}
	if _, err := c.ActivateRenewal(ctx, next, badPeer); !errors.Is(err, ErrGREUnverified) || nft.writes != writes {
		t.Fatalf("foreign generation changed the fence: %v", err)
	}
	if active, err := c.Activated(next.PredecessorID, next.PredecessorRevision); err != nil || active.ExpiresAt != oldUntil {
		t.Fatalf("predecessor changed before the switch: %v", err)
	}
	active, err := c.ActivateRenewal(ctx, next, confirmRenewal)
	if err != nil || active.ExpiresAt != next.Attempt.ValidUntil || nft.writes != writes+1 || !strings.Contains(nft.batch, "@lease") {
		t.Fatalf("selector not atomically renewed: phase=%s writes=%d err=%v", active.Phase, nft.writes, err)
	}
	if replay, err := c.ActivateRenewal(ctx, next, nil); err != nil || replay != active || nft.writes != writes+1 {
		t.Fatalf("Activate replay changed its lease: %v", err)
	}
	if _, err := c.Activated(next.PredecessorID, next.PredecessorRevision); !errors.Is(err, ErrGREStale) {
		t.Fatalf("old command survived promotion: %v", err)
	}
	st, err := nft.manager.load()
	if err != nil || st.Revision != next.Attempt.Revision || st.RenewalFloor != next.Attempt.Revision {
		t.Fatalf("promotion did not persist both fences: %v", err)
	}
}

func TestGRERenewalLostKernelReplyClosesAndFencesReplay(t *testing.T) {
	c, nft, next, _ := renewalFixture(t)
	ctx := t.Context()
	if _, err := c.StageRenewal(ctx, next); err != nil {
		t.Fatal(err)
	}
	reopened := newTestGRE(t, nft.manager.cfg)
	if _, err := reopened.Prepare(ctx, next.Attempt.Revision, next.Attempt.Spec); !errors.Is(err, ErrGREStale) {
		t.Fatalf("reservation did not survive reopening state: %v", err)
	}
	if _, err := c.ProbeRenewal(ctx, next, confirmRenewal); err != nil {
		t.Fatal(err)
	}
	nft.loseReply = true
	if _, err := c.ActivateRenewal(ctx, next, confirmRenewal); err == nil || strings.Contains(nft.batch, "@lease") {
		t.Fatalf("ambiguous selector update did not close: %v", err)
	}
	if _, err := c.ActivateRenewal(ctx, next, confirmRenewal); !errors.Is(err, ErrGREStale) {
		t.Fatalf("ambiguous operation was replayed: %v", err)
	}
	if err := c.Withdraw(ctx, next.Attempt.Spec.LinkID, next.Attempt.Revision); !errors.Is(err, ErrGREStale) {
		t.Fatalf("stale removal crossed the reserved fence: %v", err)
	}
	if err := c.Withdraw(ctx, next.Attempt.Spec.LinkID, next.Attempt.Revision+1); err != nil {
		t.Fatalf("higher revision could not clean up ambiguity: %v", err)
	}
}

func TestGRERenewalTooCloseToExpiryLeavesIncumbentFence(t *testing.T) {
	c, nft, next, _ := renewalFixture(t)
	ctx := t.Context()
	if _, err := c.StageRenewal(ctx, next); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ProbeRenewal(ctx, next, confirmRenewal); err != nil {
		t.Fatal(err)
	}
	cutoff := time.Now().Truncate(time.Second).Add(time.Second)
	c.activeTill, nft.gate.limit = cutoff, cutoff
	batch, writes := nft.batch, nft.writes
	if _, err := c.ActivateRenewal(ctx, next, confirmRenewal); err == nil || nft.writes != writes || nft.batch != batch {
		t.Fatalf("pre-switch expiry changed the incumbent fence: %v", err)
	}
	st, err := nft.manager.load()
	if err != nil || st.Revision != next.PredecessorRevision || st.RenewalFloor != next.Attempt.Revision {
		t.Fatalf("pre-switch expiry altered the revision or replay floor: %v", err)
	}
}

func TestGRERenewalKeepsProcessAcrossOldDeadline(t *testing.T) {
	root := t.TempDir()
	binary := filepath.Join(root, "synthetic-process")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexec /bin/sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	manager := New(Config{BinaryPath: binary, ConfigPath: filepath.Join(root, "config.json"), Lifetime: t.Context(), Logger: quiet(),
		Run: func(_ context.Context, _ string, _ ...string) ([]byte, error) { return nil, nil }})
	t.Cleanup(func() { _ = manager.Apply(context.Background(), nil) })
	drawing := block(`{"outbounds":[{"type":"shadowsocks","tag":"peer"}]}`)
	drawing.GRETunnels = []dto.ChainGRETunnel{{LinkID: uuid.NewString(), Revision: "10", Iface: "gre-l3"}}
	old := time.Now().Add(1600 * time.Millisecond)
	next := old.Add(800 * time.Millisecond)
	if err := manager.ApplyGRE(t.Context(), drawing, old, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	pid := manager.proc.PID()
	if pid <= 0 {
		t.Fatal("synthetic process did not start")
	}
	fingerprint, err := GREDrawingFingerprint(drawing)
	if err != nil {
		t.Fatal(err)
	}
	changed := *drawing
	changed.SocksPassword = "changed"
	bad, err := GREDrawingFingerprint(&changed)
	if err != nil {
		t.Fatal(err)
	}
	var calls int
	switchSelector := func(context.Context) (time.Time, error) { calls++; return next, nil }
	link := drawing.GRETunnels[0].LinkID
	if err := manager.RenewGREProcess(t.Context(), link, "10", "11", bad, switchSelector); !errors.Is(err, errGREProcessChanged) || calls != 0 {
		t.Fatalf("changed drawing reached selector: %v", err)
	}
	if err := manager.RenewGREProcess(t.Context(), link, "10", "11", fingerprint, switchSelector); err != nil || calls != 1 {
		t.Fatalf("renewal failed before old deadline: %v", err)
	}
	updated := manager.Accepted()
	repeat, err := GREDrawingFingerprint(updated)
	if err != nil || repeat != fingerprint || updated.GRETunnels[0].Revision != "11" {
		t.Fatal("renewal altered the incumbent drawing")
	}
	time.Sleep(time.Until(old.Add(100 * time.Millisecond)))
	if manager.proc.PID() != pid || !manager.proc.Running() {
		t.Fatal("old deadline stopped or restarted the incumbent process")
	}
	for deadline := next.Add(time.Second); manager.proc.Running() && time.Now().Before(deadline); {
		time.Sleep(25 * time.Millisecond)
	}
	if manager.proc.Running() {
		t.Fatal("process outlived the successor deadline")
	}
}
