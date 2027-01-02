package awgports

import (
	"context"
	"crypto/sha256"
	"os"
	"runtime"

	"github.com/google/uuid"
)

// A recovery worker may hold the old addresses for cleanup only. It never
// creates PortClaims, so it has no way to grant or renew a publication.
// The caller keeps the durable reservation in quarantine on every error.
type dnatCleanup struct {
	attempt    uuid.UUID
	generation dnatGeneration
	inspect    inspectDNAT
	closed     observeClosedDNAT
	// Apply must use NFNL_BATCH_GENID and submit all removals together.
	apply func(context.Context, uint32, dnatChange) error
}

// Persist a private attempt ID before the first removal. A generic drained
// marker or a marker from another attempt is never a release receipt.
// Retry a lost write only with the same immutable record for this intent.
func (l *dnatLog) cleanupTicket(intent [32]byte, create bool) (uuid.UUID, error) {
	raw, err := l.readRecord("cleanup")
	if err != nil && create {
		id, err := uuid.NewRandom()
		if err != nil {
			return uuid.Nil, ErrPortCheckUncertain
		}
		payload := append(intent[:], id[:]...)
		sum := sha256.Sum256(payload)
		if err = l.createRecord("cleanup", append(payload, sum[:]...)); err != nil {
			return uuid.Nil, err
		}
		return l.cleanupTicket(intent, false)
	}
	if err != nil || len(raw) != 2*sha256.Size+16 || [32]byte(raw) != intent {
		return uuid.Nil, ErrPortCheckUncertain
	}
	const end = sha256.Size + 16
	if sha256.Sum256(raw[:end]) != [32]byte(raw[end:]) {
		return uuid.Nil, ErrPortCheckUncertain
	}
	id := uuid.UUID(raw[sha256.Size:end])
	if id == uuid.Nil {
		return uuid.Nil, ErrPortCheckUncertain
	}
	return id, nil
}

// All members must be closed or all must already be drained. A mixed
// result cannot be the receipt of our atomic cleanup transaction.
func (d dnatCleanup) ownership(ctx context.Context, rows []dnatIntent) (bool, uint32, error) {
	if len(rows) == 0 || d.generation == nil || d.closed == nil || d.inspect == nil {
		return false, 0, ErrInvalidPortCheck
	}
	gen, err := d.generation(ctx)
	if err != nil || gen == 0 {
		return false, 0, ErrPortCheckUncertain
	}
	ns, err := currentNetworkNamespace()
	if err != nil {
		return false, 0, err
	}
	drained := false
	for i, row := range rows {
		if err = ctx.Err(); err != nil {
			return false, 0, err
		}
		p := row.Proof
		if ns != p.Namespace {
			return false, 0, ErrPortCheckUncertain
		}
		stamp, err := d.closed(ctx, dnatTable(p), row.Instance)
		if err != nil || stamp.table != row.Kernel.Table || stamp.gate != row.Kernel.Gate || stamp.instance != row.Instance ||
			(i != 0 && stamp.drained != drained) {
			return false, 0, ErrPortCheckUncertain
		}
		drained = stamp.drained
		if drained {
			if d.attempt == uuid.Nil || stamp.attempt != d.attempt {
				return false, 0, ErrPortCheckUncertain
			}
		} else {
			if stamp.attempt != uuid.Nil {
				return false, 0, ErrPortCheckUncertain
			}
			state, err := d.inspect(ctx, p, row.Instance)
			if err != nil || state != (dnatState{Identity: row.Kernel, Activated: true, Withdrawn: true}) {
				return false, 0, ErrPortCheckUncertain
			}
		}
	}
	after, err := d.generation(ctx)
	current, nsErr := currentNetworkNamespace()
	if err != nil || after != gen || nsErr != nil || current != ns {
		return false, 0, ErrPortCheckUncertain
	}
	return drained, gen, ctx.Err()
}

// Take two full flow inventories bracketed by three ownership checks.
// Never infer absence from an elapsed timer or an unchanged count.
func (d dnatCleanup) verify(ctx context.Context, rows []dnatIntent, drained bool, gen uint32, wait func(context.Context) error) error {
	for {
		var prior [sha256.Size]byte
		var busy error
		for i := range 3 {
			done, current, err := d.ownership(ctx, rows)
			if err != nil || done != drained || current != gen {
				return ErrPortCheckUncertain
			}
			if i == 2 {
				return ctx.Err()
			}
			hash := sha256.New()
			for _, row := range rows {
				if busy = checkDrained(ctx, row.Proof.Reservation, hash); busy != nil {
					break
				}
			}
			if busy != nil {
				break
			}
			digest := [sha256.Size]byte(hash.Sum(nil))
			if i != 0 && prior != digest {
				return ErrPortCheckUncertain
			}
			prior = digest
		}
		if wait == nil || ctx.Err() != nil {
			return busy
		}
		if err := wait(ctx); err != nil {
			return err
		}
	}
}

// Finish first locks and authenticates the original group. Exclusive binds
// stay held through both the generation-checked transaction and readback.
// A lost acknowledgement can be retried against all-drained tombstones.
// Success only confirms cleanup. A new assignment needs fresh authorization.
func (d dnatCleanup) finish(ctx context.Context, dir string, expected dnatAnchor, wait func(context.Context) error) error {
	return d.checkCleanup(ctx, dir, expected, wait, nil)
}

// receipts cannot write rules, create a ticket or wait for drain. The
// caller supplies its independently pinned scope. Report no partial result
// on loss of the directory lock, failed socket close or interrupted read.
func (d dnatCleanup) receipts(ctx context.Context, dir string, expected dnatAnchor) ([]CleanupEvidence, error) {
	var evidence []CleanupEvidence
	d.apply = nil
	if err := d.checkCleanup(ctx, dir, expected, nil, &evidence); err != nil {
		return nil, err
	}
	return evidence, nil
}

func (d dnatCleanup) checkCleanup(ctx context.Context, dir string, expected dnatAnchor, wait func(context.Context) error, evidence *[]CleanupEvidence) (result error) {
	if (evidence == nil && d.apply == nil) || ctx.Err() != nil {
		return ErrPortCheckUncertain
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	l, err := lockDNAT(dir)
	if err != nil {
		return err
	}
	defer func() {
		if l.Close() != nil {
			result = ErrPortCheckUncertain
		}
	}()
	rows, err := l.load(expected)
	if err != nil {
		return err
	}
	// Missing evidence is only admissible before cleanup. A damaged or
	// unreadable record also prevents createRecord via O_EXCL.
	d.attempt, _ = l.cleanupTicket(expected.Intent, false)
	drained, gen, err := d.ownership(ctx, rows)
	if err != nil {
		return err
	}
	if evidence != nil && !drained {
		return ErrPortCheckUncertain
	}
	var held []int
	defer func() {
		if releasePorts(held) != nil {
			result = ErrPortCheckUncertain
		}
	}()
	for _, row := range rows {
		r := row.Proof.Reservation
		q, err := newPortQuery(r.LocalIP, r.Transport, r.First, r.Last)
		if err != nil {
			return err
		}
		fds, err := bindPortRange(ctx, q)
		if err != nil {
			return err
		}
		held = append(held, fds...)
	}
	if err = d.verify(ctx, rows, drained, gen, wait); err != nil {
		return err
	}
	if !drained {
		d.attempt, err = l.cleanupTicket(expected.Intent, true)
		if err != nil {
			return err
		}
		// A prior process could have lost its sync acknowledgement.
		f, err := l.record("cleanup", os.O_RDONLY)
		if err != nil {
			return err
		}
		synced := f.Sync() == nil
		if f.Close() != nil || !synced || l.Sync() != nil {
			return ErrPortCheckUncertain
		}
		if _, err = l.load(expected); err != nil {
			return err
		}
		if err = d.verify(ctx, rows, false, gen, nil); err != nil {
			return err
		}
		if gen == ^uint32(0) {
			return ErrPortCheckUncertain
		}
		if err = d.apply(ctx, gen, dnatChange{rows: rows, attempt: d.attempt}); err != nil {
			return err
		}
		done, current, err := d.ownership(ctx, rows)
		if err != nil || !done || current != gen+1 {
			return ErrPortCheckUncertain
		}
		if err = d.verify(ctx, rows, true, current, nil); err != nil {
			return err
		}
	}
	if _, err = l.load(expected); err != nil {
		return err
	}
	if id, err := l.cleanupTicket(expected.Intent, false); err != nil || id != d.attempt {
		return ErrPortCheckUncertain
	}
	if evidence != nil {
		for _, row := range rows {
			p := row.Proof
			r := p.Reservation
			scope := p.mappingDigest()
			*evidence = append(*evidence, CleanupEvidence{Installation: expected.Scope.Installation, Node: p.NodeID, Generation: p.Generation, Reservation: r.Ref.ID, Attempt: d.attempt, Scope: scope, Intent: expected.Intent, Record: sha256.Sum256(append(expected.Intent[:], d.attempt[:]...))})
		}
	}
	return ctx.Err()
}
