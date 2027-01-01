package awgports

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestDNATCleanupOwnership(t *testing.T) {
	ctx := t.Context()
	ns, err := currentNetworkNamespace()
	if err != nil {
		t.Fatal(err)
	}
	p := preparePortFixture(ns, time.Now().UTC())
	row := dnatIntent{Proof: p, Instance: uuid.New(), Kernel: dnatIdentity{Table: 3, Gate: 4, Rules: [32]byte{1}}}
	stamp := closedDNAT{table: 3, gate: 4, instance: row.Instance}
	state := dnatState{Identity: row.Kernel, Activated: true, Withdrawn: true}
	gen := uint32(10)
	driver := dnatCleanup{
		generation: func(context.Context) (uint32, error) { return gen, nil },
		closed: func(_ context.Context, table string, id uuid.UUID) (closedDNAT, error) {
			if table != dnatTable(p) || id != row.Instance {
				t.Fatal("wrong table")
			}
			return stamp, nil
		},
		inspect: func(_ context.Context, proof ExitObservation, id uuid.UUID) (dnatState, error) {
			if proof != p || id != row.Instance {
				t.Fatal("wrong intent")
			}
			return state, nil
		},
	}
	rows := []dnatIntent{row}
	verify := func(drained, ok bool) {
		t.Helper()
		got, g, err := driver.ownership(ctx, rows)
		if (err == nil) != ok || ok && (got != drained || g != gen) {
			t.Fatalf("unexpected ownership drained=%v ok=%v", drained, ok)
		}
	}
	verify(false, true)
	state.Permitted = true
	verify(false, false)
	state.Permitted = false
	state.Withdrawn = false
	verify(false, false)
	state.Withdrawn = true
	state.Identity.Rules[0]++
	verify(false, false)
	state.Identity = row.Kernel
	stamp.instance = uuid.New()
	verify(false, false)
	stamp.instance = row.Instance
	stamp.gate++
	verify(false, false)
	stamp.gate--
	stamp.drained = true
	verify(true, false)
	driver.attempt = uuid.New()
	stamp.attempt = uuid.New()
	verify(true, false)
	stamp.attempt = driver.attempt
	verify(true, true)
	stamp.table++
	verify(true, false)
	stamp.table--
	driver.generation = func(context.Context) (uint32, error) { gen++; return gen, nil }
	verify(true, false)
}

func TestDNATCleanupTicket(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	l, err := lockDNAT(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	digest := [32]byte{4}
	reject := func(hash [32]byte, create bool) {
		t.Helper()
		if id, err := l.cleanupTicket(hash, create); err == nil || id != uuid.Nil {
			t.Fatal("unverified ticket")
		}
	}
	reject(digest, false)
	first, err := l.cleanupTicket(digest, true)
	if err != nil || first == uuid.Nil {
		t.Fatal("missing attempt")
	}
	reject([32]byte{7}, true)
	if next, err := l.cleanupTicket(digest, true); err != nil || next != first {
		t.Fatal("changed attempt")
	}
	path := filepath.Join(dir, "cleanup")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	corrupt := append([]byte(nil), raw...)
	corrupt[34] ^= 1
	for _, invalid := range [][]byte{nil, raw[:len(raw)-1], corrupt, append(raw, 1)} {
		if err = os.WriteFile(path, invalid, 0600); err != nil {
			t.Fatal(err)
		}
		reject(digest, false)
		reject(digest, true)
	}
}
