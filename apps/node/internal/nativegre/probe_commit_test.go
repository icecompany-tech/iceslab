package nativegre

import (
	"context"
	"testing"
	"time"
)

type changedProbeFence struct{ *fakeKernel }

func (k changedProbeFence) CheckProbeFence(ctx context.Context, d Drawing) (ProbeWitness, error) {
	w, err := k.fakeKernel.CheckProbeFence(ctx, d)
	w.TableHandle++
	return w, err
}

func TestControlProbeSupersession(t *testing.T) {
	for _, mode := range []string{"inspection", "cancel", "reset write", "proof write", "replaced table", "foreign deadline"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			f := testFixture()
			entry, exit := newTestControl(t, &f, EntrySide), newTestControl(t, &f, ExitSide)
			req := NativeGRECommitRequest{Fence: exit.fence, EntryProbe: prepareAndProbe(t, ctx, entry)}
			if mode == "proof write" {
				if _, err := exit.prepare(ctx); err != nil {
					t.Fatal(err)
				}
				req.ExitProbe = exit.kernel.probe
			} else {
				req.ExitProbe = prepareAndProbe(t, ctx, exit)
			}
			probeCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			inspect := exit.control.inspect
			fence := exit.fence
			switch mode {
			case "inspection":
				exit.control.inspect = func(context.Context, NativeGREFence) (Admission, error) { return Admission{}, errFixtureFailure }
			case "cancel":
				cancel()
			case "reset write", "proof write":
				exit.journal.failPhase = Prepared
			case "replaced table":
				exit.control.executor.fence = changedProbeFence{exit.kernel}
			case "foreign deadline":
				fence.ValidUntil = fence.ValidUntil.Add(time.Second)
			}
			if mode != "replaced table" {
				if _, err := exit.control.Probe(probeCtx, fence); err == nil {
					t.Fatal("invalid probe succeeded")
				}
			}
			exit.control.inspect = inspect
			exit.journal.failPhase = 0
			_, err := exit.control.Commit(ctx, req)
			want := mode == "foreign deadline"
			if (err == nil) != want || exit.kernel.allows() != want {
				t.Fatalf("commit after failed probe: %v, allowed %v", err, exit.kernel.allows())
			}
		})
	}
}

func TestControlPendingProbeBlocksOldCommit(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	f := testFixture()
	entry, exit := newTestControl(t, &f, EntrySide), newTestControl(t, &f, ExitSide)
	req := NativeGRECommitRequest{Fence: exit.fence, EntryProbe: prepareAndProbe(t, ctx, entry), ExitProbe: prepareAndProbe(t, ctx, exit)}
	pending := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	inspect := exit.control.inspect
	// The first inspection belongs to the re-probe, the next to Commit.
	exit.control.inspect = func(ctx context.Context, f NativeGREFence) (Admission, error) {
		select {
		case <-pending:
			return inspect(ctx, f)
		default:
			close(pending)
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return Admission{}, errFixtureFailure
	}
	go func() { _, err := exit.control.Probe(ctx, exit.fence); done <- err }()
	select {
	case <-ctx.Done():
		t.Fatal("probe failed to enter inspection")
	case <-pending:
	}
	_, commitErr := exit.control.Commit(ctx, req)
	close(release)
	probeErr := <-done
	if ctx.Err() != nil || probeErr == nil || commitErr == nil || exit.kernel.allows() {
		t.Fatalf("commit during inspection: %v, probe: %v", commitErr, probeErr)
	}
}
