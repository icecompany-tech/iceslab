package awgports

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
)

// The reader must identify the per-instance permit, the complete static
// ruleset (including maps, hooks and handles), and the withdrawal marker.
// Counters and remaining lifetimes are not stable identities.
type dnatIdentity struct {
	Table, Gate uint64
	Rules       [32]byte
}

type dnatState struct {
	Identity                                 dnatIdentity
	Pending, Activated, Permitted, Withdrawn bool
}

type inspectDNAT func(context.Context, ExitObservation, uuid.UUID) (dnatState, error)

type dnatIntent struct {
	Proof    ExitObservation
	Instance uuid.UUID
	Plan     [32]byte
	Kernel   dnatIdentity
}

func newDNATIntent(p ExitObservation, id uuid.UUID, s dnatState, at time.Time) (dnatIntent, error) {
	batch, err := dnatBatch(p, id, at)
	if err != nil || s.Pending || s.Activated || s.Permitted || s.Withdrawn || s.Identity.Table == 0 || s.Identity.Gate == 0 || s.Identity.Rules == [32]byte{} {
		return dnatIntent{}, ErrPortCheckUncertain
	}
	return dnatIntent{p.normalized(), id, sha256.Sum256([]byte(batch)), s.Identity}, nil
}

// One trusted pre-existing directory per installation group. An incomplete
// file blocks activation and is never automatically repaired or truncated.
type dnatLog struct{ *os.File }

func ownedDNAT(f *os.File, mode uint32) bool {
	var st syscall.Stat_t
	return syscall.Fstat(int(f.Fd()), &st) == nil && st.Uid == uint32(os.Geteuid()) && st.Mode == mode && (mode&syscall.S_IFMT != syscall.S_IFREG || st.Nlink == 1)
}

func lockDNAT(dir string) (*dnatLog, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return nil, ErrInvalidPortCheck
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || resolved != dir {
		return nil, ErrPortCheckUncertain
	}
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, ErrPortCheckUncertain
	}
	if !ownedDNAT(f, syscall.S_IFDIR|0700) || syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil, ErrPortCheckUncertain
	}
	return &dnatLog{f}, nil
}

func (l *dnatLog) record(name string, flags int) (*os.File, error) {
	if name != "intent" && name != "anchor" && name != "cleanup" {
		return nil, ErrInvalidPortCheck
	}
	fd, err := syscall.Openat(int(l.Fd()), name, flags|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0600)
	runtime.KeepAlive(l)
	if err != nil {
		return nil, ErrPortCheckUncertain
	}
	f := os.NewFile(uintptr(fd), name)
	if !ownedDNAT(f, syscall.S_IFREG|0600) {
		f.Close()
		return nil, ErrPortCheckUncertain
	}
	return f, nil
}

const maxIntentBytes = 1 << 20

type dnatRecord struct {
	Format int
	Scope  dnatScope
	Rows   []dnatIntent
}

func encodeDNAT(scope dnatScope, rows []dnatIntent) ([]byte, error) {
	actual, err := controllerScope(scope.Installation, rows)
	if err != nil || !scope.matches(actual) {
		return nil, ErrPortCheckUncertain
	}
	for _, row := range rows {
		p := row.Proof
		// An expired record must still be withdrawable. Validate its original
		// geometry without asserting that its deadline is still in the future.
		check, err := newDNATIntent(p, row.Instance, dnatState{Identity: row.Kernel}, p.RouteUntil.Add(-2*time.Second))
		if err != nil || row != check {
			return nil, ErrPortCheckUncertain
		}
	}
	raw, err := json.Marshal(dnatRecord{Format: 2, Scope: scope, Rows: rows})
	if err != nil || len(raw) > maxIntentBytes {
		return nil, ErrPortCheckUncertain
	}
	return raw, nil
}

func (l *dnatLog) save(scope dnatScope, rows []dnatIntent) ([32]byte, error) {
	raw, err := encodeDNAT(scope, rows)
	if err != nil {
		return [32]byte{}, err
	}
	if err = l.createRecord("intent", raw); err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(raw), nil
}

func (l *dnatLog) createRecord(name string, raw []byte) error {
	f, err := l.record(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY)
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err != nil || closeErr != nil || l.Sync() != nil {
		return ErrPortCheckUncertain
	}
	return nil
}

func (l *dnatLog) readRecord(name string) ([]byte, error) {
	f, err := l.record(name, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxIntentBytes+1))
	if err != nil || len(raw) > maxIntentBytes {
		return nil, ErrPortCheckUncertain
	}
	return raw, nil
}

func (l *dnatLog) load(expected dnatAnchor) ([]dnatIntent, error) {
	raw, err := l.readRecord("intent")
	var record dnatRecord
	if err != nil || sha256.Sum256(raw) != expected.Intent || json.Unmarshal(raw, &record) != nil || !expected.Scope.matches(record.Scope) {
		return nil, ErrPortCheckUncertain
	}
	// Reconstruct the scope from the actual rows too. A correct digest
	// of a foreign journal cannot authorize withdrawal under this scope.
	canonical, err := encodeDNAT(expected.Scope, record.Rows)
	if err != nil || !bytes.Equal(canonical, raw) {
		return nil, ErrPortCheckUncertain
	}
	return record.Rows, nil
}

type dnatGeneration func(context.Context) (uint32, error)

// The caller holds the directory lock across preparation and installation.
// Never expose a grant before the immutable intent is durable and reread.
func (l *dnatLog) prepareGrants(ctx context.Context, claims []*PortClaim, inspect inspectDNAT, generation dnatGeneration, prepare func(context.Context, string) error, installation uuid.UUID, pin func(dnatAnchor) error) ([32]byte, uint32, []dnatIntent, error) {
	if installation == uuid.Nil || pin == nil || generation == nil || prepare == nil || inspect == nil || len(claims) == 0 || len(claims) > 256 {
		return [32]byte{}, 0, nil, ErrInvalidPortCheck
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var plan strings.Builder
	for _, c := range claims {
		if c == nil {
			return [32]byte{}, 0, nil, ErrInvalidPortCheck
		}
		batch, err := c.dnat(ctx)
		if err != nil {
			return [32]byte{}, 0, nil, err
		}
		plan.WriteString(batch)
	}
	// Only our exclusive create transaction may have advanced the ruleset
	// before the first fingerprint. Never adopt a pre-existing table.
	before, err := generation(ctx)
	if err != nil || before == 0 || before == ^uint32(0) {
		return [32]byte{}, 0, nil, ErrPortCheckUncertain
	}
	// prepare must submit these exact bytes as one transaction and report
	// success only on a kernel ACK. A failed preparation never arms.
	if err = prepare(ctx, plan.String()); err != nil {
		return [32]byte{}, 0, nil, err
	}
	stable := func() bool {
		current, err := generation(ctx)
		return err == nil && current == before+1 && ctx.Err() == nil
	}
	rows := make([]dnatIntent, len(claims))
	for i, c := range claims {
		if c.state.Load() != claimStaged {
			return [32]byte{}, 0, nil, ErrPortCheckUncertain
		}
		s, err := inspect(ctx, c.proof, c.instance)
		if err != nil {
			return [32]byte{}, 0, nil, err
		}
		rows[i], err = newDNATIntent(c.proof, c.instance, s, time.Now())
		if err != nil {
			return [32]byte{}, 0, nil, err
		}
	}
	if !stable() {
		return [32]byte{}, 0, nil, ErrPortCheckUncertain
	}
	scope, err := controllerScope(installation, rows)
	if err != nil {
		return [32]byte{}, 0, nil, err
	}
	digest, err := l.save(scope, rows)
	if err != nil {
		return [32]byte{}, 0, nil, err
	}
	anchor := dnatAnchor{Scope: scope, Intent: digest}
	if _, err = l.load(anchor); err != nil {
		return [32]byte{}, 0, nil, err
	}
	if err = pin(anchor); err != nil {
		return [32]byte{}, 0, nil, err
	}
	for i, c := range claims {
		s, err := inspect(ctx, c.proof, c.instance)
		if err != nil || s != (dnatState{Identity: rows[i].Kernel}) {
			return [32]byte{}, 0, nil, ErrPortCheckUncertain
		}
		_, err = c.Check(ctx)
		if err != nil {
			return [32]byte{}, 0, nil, err
		}
	}
	if !stable() {
		return [32]byte{}, 0, nil, ErrPortCheckUncertain
	}
	// The writer must pass this nonzero generation as NFNL_BATCH_GENID.
	return digest, before + 1, rows, nil
}

// expected is pinned independently by the controller before activation.
// Recovery has no authority to recreate a socket claim, rearm a permit,
// delete hooks or release a reservation. The writer applies one atomic batch
// with NFNL_BATCH_GENID, never an unconditional write by name.
func recoverDNAT(ctx context.Context, dir string, expected dnatAnchor, inspect inspectDNAT, generation dnatGeneration, apply func(context.Context, uint32, dnatChange) error) error {
	if generation == nil || inspect == nil || apply == nil || !expected.Scope.valid() || expected.Intent == [32]byte{} {
		return ErrInvalidPortCheck
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	l, err := lockDNAT(dir)
	if err != nil {
		return err
	}
	defer l.Close()
	rows, err := l.load(expected)
	if err != nil {
		return err
	}
	var batch dnatChange
	for _, confirm := range []bool{false, true} {
		gen, err := generation(ctx)
		if err != nil || gen == 0 {
			return ErrPortCheckUncertain
		}
		for _, row := range rows {
			if err = ctx.Err(); err != nil {
				return err
			}
			s, err := inspect(ctx, row.Proof, row.Instance)
			if err != nil || s.Identity != row.Kernel || s.Permitted && !s.Activated || s.Pending && (s.Activated || s.Permitted || s.Withdrawn) {
				return ErrPortCheckUncertain
			}
			if s.Withdrawn {
				if !s.Activated || s.Permitted {
					return ErrPortCheckUncertain
				}
				continue
			}
			if confirm {
				return ErrPortCheckUncertain
			}
			batch.cancelPending = s.Pending
			batch.rows = append(batch.rows, row)
		}
		if current, err := generation(ctx); err != nil || current != gen {
			return ErrPortCheckUncertain
		}
		if !confirm && len(batch.rows) != 0 {
			if err = ctx.Err(); err != nil {
				return err
			}
			if err = apply(ctx, gen, batch); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}
