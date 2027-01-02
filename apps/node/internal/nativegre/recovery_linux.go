package nativegre

import (
	"context"
	"time"
)

// RecoveryFenceBackend must close all independently identified native GRE
// permits for this pinned journal identity, namespace and node, including
// prior process generations. It retains the corresponding denies and leaves Direct, AWG,
// proxy-over-GRE and foreign objects alone. This must work without a journal.
// An unclassifiable object or an unverifiable close must return an error.
type RecoveryFenceBackend interface {
	FenceBackend
	FenceForRecovery(context.Context, Endpoint, JournalIdentity) error
}

type RecoveredExecutor struct {
	Executor *Executor
	journal  *fileJournal
	fence    RecoveryFenceBackend
	closeErr error // guarded by the journal gate
}

// OpenRecoveredExecutor acquires the private journal lease, fences old
// traffic, then finishes cleanup for each durable nonterminal owner before
// returning an executor. It never initializes lost state or replays an open.
// If the directory lease itself is unavailable no executor is returned, and
// extant permits remain subject to their independent kernel timeout.
func OpenRecoveredExecutor(ctx context.Context, local Endpoint, netlink NetlinkBackend,
	fence RecoveryFenceBackend, path string, id JournalIdentity,
) (*RecoveredExecutor, error) {
	if local.Namespace != id.Namespace || local.NodeID != id.NodeID {
		return nil, ErrJournalUnavailable
	}
	j, err := lockFileJournal(path, id)
	if err != nil {
		return nil, err
	}
	executor, err := NewExecutor(local, netlink, fence, j)
	if err != nil {
		j.release()
		return nil, err
	}
	runtime := &RecoveredExecutor{Executor: executor, journal: j, fence: fence}
	// Reject a mismatched installation before the first recovery action.
	// Publish the source only by returning the recovered executor.
	if backend, ok := netlink.(*LinuxNetlink); ok {
		if backend == nil || backend.routes == nil || backend.links == nil || backend.links.id != id || backend.links.local != local {
			j.release()
			return nil, ErrNativeGREInvalid
		}
		if _, err := NewRecoveredLinuxInventory(runtime, backend.routes); err != nil {
			j.release()
			return nil, err
		}
	}
	if err := runtime.recover(ctx); err != nil {
		j.release()
		return nil, err
	}
	j.onLoss = func() error {
		timeout, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		return fence.FenceForRecovery(timeout, local, id)
	}
	return runtime, nil
}

func (r *RecoveredExecutor) recover(ctx context.Context) error {
	if err := r.fence.FenceForRecovery(ctx, r.Executor.local, r.journal.id); err != nil {
		return err
	}
	snap, err := r.journal.read()
	if err != nil {
		return err
	}
	for _, record := range snap.Records {
		if record.Phase == Closed {
			continue
		}
		if err := r.Executor.Recover(ctx, record.Owner.Slot); err != nil {
			return err
		}
	}
	return nil
}

// Close fences the running executor before releasing its directory lease.
// The next startup uses the durable records for any remaining exact cleanup.
func (r *RecoveredExecutor) Close(ctx context.Context) error {
	j := r.journal
	unlock, err := j.take(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if j.closed {
		return r.closeErr
	}
	// Once the lease is released, only a new runtime can retry fencing.
	// Retain a failed result so repeats cannot acknowledge an unverified close.
	r.closeErr = r.fence.FenceForRecovery(ctx, r.Executor.local, j.id)
	j.closed = true
	j.release()
	return r.closeErr
}
