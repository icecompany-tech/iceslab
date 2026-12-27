package nativegre

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

type recoveryKernel struct {
	*fakeKernel
	identity      JournalIdentity
	foreignPermit bool
	fenceErr      error
}

func (k *recoveryKernel) FenceForRecovery(_ context.Context, local Endpoint, id JournalIdentity) error {
	if local.Namespace != k.observed.Namespace || local.NodeID != k.observed.Claims.NodeID || id != k.identity {
		return ErrNativeGREConflict
	}
	k.events = append(k.events, "startup-fence")
	if k.fenceErr != nil {
		return k.fenceErr
	}
	k.permit = time.Time{}
	return nil
}

func journalFixture() (fixture, JournalIdentity, Endpoint, *recoveryKernel) {
	f := testFixture()
	id := JournalIdentity{StoreID: testID(51), NodeID: f.exit.Claims.NodeID, Namespace: f.exit.Namespace}
	local := Endpoint{Namespace: id.Namespace, NodeID: id.NodeID, Generation: f.exit.Generation}
	kernel := &recoveryKernel{fakeKernel: &fakeKernel{observed: f.exit, now: &f.now}, identity: id, foreignPermit: true}
	return f, id, local, kernel
}

func initializeTestJournal(t *testing.T, id JournalIdentity) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "native-gre")
	if err := InitializeFileJournal(path, id); err != nil {
		t.Fatal(err)
	}
	return path
}

func journalRecord(t *testing.T, f fixture, phase Phase) Record {
	t.Helper()
	owner, _, _, _, err := drawingIdentity(f.plan, f.exit)
	if err != nil {
		t.Fatal(err)
	}
	r := Record{Owner: owner, Phase: phase, ValidUntil: f.plan.ValidUntil}
	if phase == Opening || phase == Active || phase == Prepared {
		r.ProbeSHA[0] = 1
	}
	return r
}

func loadTestRecord(t *testing.T, j *fileJournal, slot Slot) Record {
	t.Helper()
	unlock, err := j.Lock(t.Context(), slot)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	r, err := j.Load(t.Context(), slot)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// The child exits on purpose after durable Opening and before any cleanup.
// It owns only its synthetic journal lease and never uses a network backend.
func crashJournalChild(t *testing.T, path string) {
	t.Helper()
	f, id, _, _ := journalFixture()
	j, err := lockFileJournal(path, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, phase := range []Phase{Preparing, Prepared, Opening} {
		r := journalRecord(t, f, phase)
		if err := j.Store(t.Context(), r.Owner.Slot, r); err != nil {
			t.Fatal(err)
		}
	}
	f.plan.LinkID = testID(53)
	tombstone := journalRecord(t, f, Closed)
	if err := j.Store(t.Context(), tombstone.Owner.Slot, tombstone); err != nil {
		t.Fatal(err)
	}
	os.Exit(23)
}

func TestFileJournalRecoveryAfterProcessCrash(t *testing.T) {
	if path := os.Getenv("ICESLAB_NATIVEGRE_TEST_CHILD_DIR"); path != "" {
		crashJournalChild(t, path)
		return
	}
	f, id, local, kernel := journalFixture()
	path := initializeTestJournal(t, id)
	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestFileJournalRecoveryAfterProcessCrash$")
	child.Env = append(os.Environ(), "ICESLAB_NATIVEGRE_TEST_CHILD_DIR="+path)
	out, err := child.CombinedOutput()
	var status *exec.ExitError
	if !errors.As(err, &status) || status.ExitCode() != 23 {
		t.Fatalf("child did not exit at the durable crash point: %v, %s", err, out)
	}
	current := journalRecord(t, f, Opening)
	kernel.guard.Owner, kernel.drawing.Owner, kernel.permit = current.Owner, current.Owner, f.plan.ValidUntil
	local.Generation = testID(52)
	runtime, err := OpenRecoveredExecutor(t.Context(), local, kernel, kernel, path, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close(context.Background()) })
	if !slices.Equal(kernel.events, []string{"startup-fence", "close", "remove"}) ||
		kernel.allows() || !kernel.foreignPermit || kernel.drawing.Owner != (Owner{}) || kernel.guard.Owner != current.Owner {
		t.Fatalf("unexpected recovery effects: %v", kernel.events)
	}
	got := loadTestRecord(t, runtime.journal, current.Owner.Slot)
	if got.Owner != current.Owner || got.Phase != Closed || got.ProbeSHA != [32]byte{} {
		t.Fatal("cleanup lost the previous generation's high-water mark")
	}
	tombstone := current.Owner.Slot
	tombstone.LinkID = testID(53)
	if got := loadTestRecord(t, runtime.journal, tombstone); got.Phase != Closed || got.Owner.Revision != 1 {
		t.Fatal("existing revoke did not survive restart")
	}
	f.plan.Exit.Generation = local.Generation
	f.plan.AttemptID = testID(54)
	if _, err := runtime.Executor.preparePlan(t.Context(), f.plan, f.pair, f.entry.Claims); !errors.Is(err, ErrNativeGREConflict) {
		t.Fatalf("same revision crossed restart fence: %v", err)
	}
}

func TestFileJournalFailsClosedWithUnknownHistory(t *testing.T) {
	for _, name := range []string{"missing-snapshot", "truncated", "wrong-identity", "loose-mode", "symlink", "missing-directory"} {
		t.Run(name, func(t *testing.T) {
			_, id, local, kernel := journalFixture()
			path := initializeTestJournal(t, id)
			file := filepath.Join(path, journalFile)
			var err error
			switch name {
			case "missing-snapshot":
				err = os.Remove(file)
			case "truncated":
				err = os.Truncate(file, 7)
			case "wrong-identity":
				id.StoreID = testID(55)
				kernel.identity = id
			case "loose-mode":
				err = os.Chmod(file, 0o644)
			case "symlink":
				target := filepath.Join(path, "other")
				if err := os.Rename(file, target); err != nil {
					t.Fatal(err)
				}
				err = os.Symlink(target, file)
			case "missing-directory":
				err = os.Rename(path, path+"-missing")
			}
			if err != nil {
				t.Fatal(err)
			}
			runtime, err := OpenRecoveredExecutor(t.Context(), local, kernel, kernel, path, id)
			if runtime != nil || !errors.Is(err, ErrJournalUnavailable) {
				t.Fatalf("unknown history opened: %v", err)
			}
			want := []string{"startup-fence"}
			if name == "missing-directory" {
				want = nil
			}
			if !slices.Equal(kernel.events, want) {
				t.Fatalf("unexpected effects with unknown history: %v", kernel.events)
			}
			if name != "missing-directory" && InitializeFileJournal(path, id) == nil {
				t.Fatal("initializer overwrote an existing history directory")
			}
		})
	}
}

func TestFileJournalRecoveryRetriesCleanup(t *testing.T) {
	f, id, local, kernel := journalFixture()
	path := initializeTestJournal(t, id)
	j, err := lockFileJournal(path, id)
	if err != nil {
		t.Fatal(err)
	}
	prior := journalRecord(t, f, Preparing)
	err = j.Store(t.Context(), prior.Owner.Slot, prior)
	j.release()
	if err != nil {
		t.Fatal(err)
	}
	kernel.fenceErr = errFixtureFailure
	if runtime, err := OpenRecoveredExecutor(t.Context(), local, kernel, kernel, path, id); runtime != nil ||
		!errors.Is(err, errFixtureFailure) || !slices.Equal(kernel.events, []string{"startup-fence"}) {
		t.Fatalf("startup ignored failed fencing: %v, %v", err, kernel.events)
	}
	kernel.fenceErr = nil
	kernel.events = nil
	kernel.failClose = true
	if runtime, err := OpenRecoveredExecutor(t.Context(), local, kernel, kernel, path, id); runtime != nil ||
		!errors.Is(err, errFixtureFailure) || !slices.Equal(kernel.events, []string{"startup-fence", "close"}) {
		t.Fatalf("ambiguous old effects admitted: %v, %v", err, kernel.events)
	}
	j, err = lockFileJournal(path, id)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := j.read()
	j.release()
	if err != nil || len(snap.Records) != 1 || snap.Records[0].Phase != Closing {
		t.Fatalf("cleanup intent was not durable: %v", err)
	}
	kernel.failClose = false
	kernel.events = nil
	runtime, err := OpenRecoveredExecutor(t.Context(), local, kernel, kernel, path, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close(context.Background()) })
	if !slices.Equal(kernel.events, []string{"startup-fence", "close", "remove"}) ||
		loadTestRecord(t, runtime.journal, prior.Owner.Slot).Phase != Closed {
		t.Fatalf("retry failed to complete exact cleanup: %v", kernel.events)
	}
}

func TestFileJournalRevocationOutlivesRuntime(t *testing.T) {
	f, id, local, kernel := journalFixture()
	kernel.now = &f.now
	path := initializeTestJournal(t, id)
	runtime, err := OpenRecoveredExecutor(t.Context(), local, kernel, kernel, path, id)
	if err != nil {
		t.Fatal(err)
	}
	makeControl := func(r *RecoveredExecutor) *Control {
		t.Helper()
		r.Executor.now = func() time.Time { return f.now }
		r.Executor.after = func(time.Duration, func()) {}
		control, err := NewControl(r.Executor, func(context.Context, NativeGREFence) (Admission, error) {
			return Admission{Plan: f.plan, Pair: f.pair, Peer: f.entry.Claims,
				Entry: NativeGREAgent{NodeID: f.entry.Claims.NodeID, Generation: f.entry.Generation, NativeGREv1: true},
				Exit:  NativeGREAgent{NodeID: f.exit.Claims.NodeID, Generation: f.exit.Generation, NativeGREv1: true},
			}, nil
		}, kernel)
		if err != nil {
			t.Fatal(err)
		}
		return control
	}
	makeFence := func() NativeGREFence {
		t.Helper()
		digest, err := f.plan.Digest()
		if err != nil {
			t.Fatal(err)
		}
		return planFence(f.plan, ExitSide, digest)
	}
	revoked := makeFence()
	control := makeControl(runtime)
	if _, err := control.Revoke(t.Context(), revoked); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	runtime, err = OpenRecoveredExecutor(t.Context(), local, kernel, kernel, path, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close(context.Background()) })
	control = makeControl(runtime)
	if _, err := control.Prepare(t.Context(), NativeGREPrepareRequest{Plan: f.plan, Fence: revoked}); !errors.Is(err, ErrNativeGREConflict) {
		t.Fatalf("prepare replay crossed persisted revoke: %v", err)
	}
	if _, err := control.Commit(t.Context(), NativeGRECommitRequest{Fence: revoked}); !errors.Is(err, ErrNativeGREConflict) {
		t.Fatalf("commit replay crossed persisted revoke: %v", err)
	}
	f.plan.Revision = "2"
	f.plan.AttemptID = testID(56)
	next := makeFence()
	if _, err := control.Prepare(t.Context(), NativeGREPrepareRequest{Plan: f.plan, Fence: next}); err != nil || kernel.allows() {
		t.Fatalf("next revision could not be safely staged: %v", err)
	}
	if _, err := control.Revoke(t.Context(), revoked); err != nil || kernel.drawing.Owner.Revision != 2 {
		t.Fatalf("stale revoke touched newer resources: %v", err)
	}
}

func TestFileJournalRuntimeLossAndExclusiveLease(t *testing.T) {
	f, id, local, kernel := journalFixture()
	path := initializeTestJournal(t, id)
	runtime, err := OpenRecoveredExecutor(t.Context(), local, kernel, kernel, path, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close(context.Background()) })
	if other, err := OpenRecoveredExecutor(t.Context(), local, kernel, kernel, path, id); other != nil ||
		!errors.Is(err, ErrJournalBusy) || !slices.Equal(kernel.events, []string{"startup-fence"}) {
		t.Fatalf("competing startup interrupted a live journal: %v", err)
	}
	current := journalRecord(t, f, Preparing)
	file := filepath.Join(path, journalFile)
	recoveryCopy := filepath.Join(path, "hidden")
	if err := os.Rename(file, recoveryCopy); err != nil {
		t.Fatal(err)
	}
	kernel.permit = f.plan.ValidUntil
	if err := runtime.Executor.Recover(t.Context(), current.Owner.Slot); !errors.Is(err, ErrJournalUnavailable) ||
		kernel.allows() || !slices.Equal(kernel.events, []string{"startup-fence", "startup-fence"}) {
		t.Fatalf("loss was not latched and fenced: %v, %v", err, kernel.events)
	}
	if err := os.Rename(recoveryCopy, file); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.journal.Lock(t.Context(), current.Owner.Slot); !errors.Is(err, ErrJournalUnavailable) {
		t.Fatalf("restoring journal bytes unlatched the running executor: %v", err)
	}
}
