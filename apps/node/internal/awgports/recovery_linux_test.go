package awgports

import (
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestDNATRecovery(t *testing.T) {
	ns, err := currentNetworkNamespace()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err = os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	now := time.Now().UTC()
	proof := preparePortFixture(ns, now)
	id := uuid.New()
	state := dnatState{Identity: dnatIdentity{Table: 42, Gate: 11, Rules: [32]byte{1}}}
	row, err := newDNATIntent(proof, id, state, now)
	if err != nil {
		t.Fatal(err)
	}
	log, err := lockDNAT(dir)
	if err != nil {
		t.Fatal(err)
	}
	if other, err := lockDNAT(dir); err == nil || other != nil {
		t.Fatal("parallel controller")
	}
	rows := []dnatIntent{row}
	scope, err := controllerScope(uuid.New(), rows)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := log.save(scope, rows)
	anchor := dnatAnchor{Scope: scope, Intent: digest}
	if err != nil {
		t.Fatal(err)
	}
	if _, err = log.save(scope, rows); err == nil {
		t.Fatal("overwritten checkpoint")
	}
	if err = log.Close(); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "intent")
	raw, err := os.ReadFile(file)
	if err != nil || sha256.Sum256(raw) != digest {
		t.Fatal("checkpoint")
	}
	inspect := func(_ context.Context, p ExitObservation, instance uuid.UUID) (dnatState, error) {
		if p != proof || instance != id {
			t.Fatal("wrong publication")
		}
		return state, nil
	}
	generation := func(context.Context) (uint32, error) { return 101, nil }
	applied := 0
	apply := func(_ context.Context, gen uint32, batch dnatChange) error {
		if gen != 101 || batch.attempt != uuid.Nil || len(batch.rows) != 1 || batch.rows[0] != row {
			t.Fatal("non-withdrawal")
		}
		applied++
		return nil
	}
	refused := func(sum [32]byte) {
		t.Helper()
		if recoverDNAT(ctx, dir, dnatAnchor{Scope: scope, Intent: sum}, inspect, generation, apply) == nil || applied != 0 {
			t.Fatal("uncertain withdrawal")
		}
	}
	state.Pending = true
	state.Permitted = true
	refused(digest)
	state.Permitted = false
	state.Activated = true
	refused(digest)
	state.Activated = false
	recovered := 0
	cancelPending := func(_ context.Context, gen uint32, change dnatChange) error {
		if gen != 101 || !change.cancelPending || change.attempt != uuid.Nil || len(change.rows) != 1 || change.rows[0] != row {
			t.Fatal("wrong pending cancellation")
		}
		state = dnatState{Identity: row.Kernel, Activated: true, Withdrawn: true}
		recovered++
		return nil
	}
	for i := 0; i < 2; i++ {
		if recoverDNAT(ctx, dir, anchor, inspect, generation, cancelPending) != nil || recovered != 1 {
			t.Fatal("restart did not close pending submission exactly once")
		}
	}
	state = dnatState{Identity: row.Kernel}
	refused([32]byte{2})
	otherInstall := anchor
	otherInstall.Scope.Installation = uuid.New()
	if recoverDNAT(ctx, dir, otherInstall, inspect, generation, apply) == nil || applied != 0 {
		t.Fatal("wrong installation")
	}
	seq := uint32(100)
	if recoverDNAT(ctx, dir, anchor, inspect, func(context.Context) (uint32, error) { seq++; return seq, nil }, apply) == nil || applied != 0 {
		t.Fatal("changed generation")
	}
	state.Identity.Table++
	refused(digest)
	state.Identity.Table--
	state.Identity.Gate++
	refused(digest)
	state.Identity.Gate--
	state.Identity.Rules[0]++
	refused(digest)
	state.Identity.Rules[0]--
	if os.Chmod(file, 0644) != nil {
		t.Fatal("chmod")
	}
	refused(digest)
	if os.Chmod(file, 0600) != nil {
		t.Fatal("chmod")
	}
	if os.WriteFile(file, append(raw, ' '), 0600) != nil {
		t.Fatal("append")
	}
	refused(digest)
	refused(sha256.Sum256(append(raw, ' ')))
	if os.WriteFile(file, raw, 0600) != nil {
		t.Fatal("restore")
	}
	other := filepath.Join(dir, "alias")
	if os.Link(file, other) != nil {
		t.Fatal("link")
	}
	refused(digest)
	if os.Remove(other) != nil {
		t.Fatal("unlink")
	}
	state.Activated = true
	state.Permitted = true
	if recoverDNAT(ctx, dir, anchor, inspect, generation, apply) == nil || applied != 1 {
		t.Fatal("missing readback")
	}
	if recoverDNAT(ctx, dir, anchor, inspect, generation, func(ctx context.Context, gen uint32, b dnatChange) error {
		state.Withdrawn = true
		state.Permitted = false
		return apply(ctx, gen, b)
	}) != nil || applied != 2 {
		t.Fatal("unconfirmed withdrawal")
	}
	if recoverDNAT(ctx, dir, anchor, inspect, generation, apply) != nil || applied != 2 {
		t.Fatal("repeat changed kernel")
	}
	applied = 0
	if os.Rename(file, other) != nil {
		t.Fatal("rename")
	}
	refused(digest)
	if os.Symlink(other, file) != nil {
		t.Fatal("symlink")
	}
	refused(digest)
}
