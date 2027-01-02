package awgports

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestDNATControllerRestart(t *testing.T) {
	ns, err := currentNetworkNamespace()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err = os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	p := preparePortFixture(ns, time.Now().UTC())
	install := uuid.New()
	rows := []dnatIntent{{Proof: p}}
	authority, err := controllerScope(install, rows)
	if err != nil {
		t.Fatal(err)
	}
	anchor := dnatAnchor{Scope: authority, Intent: [32]byte{35}}
	l, err := lockDNAT(dir)
	if err != nil {
		t.Fatal(err)
	}
	refused := func(scope dnatScope) {
		t.Helper()
		if got, err := l.lookup(scope); err == nil || got != [32]byte{} {
			t.Fatal("untrusted reference")
		}
	}
	refused(authority)
	wrong := authority
	wrong.Installation = uuid.New()
	if l.pin(wrong, anchor) == nil {
		t.Fatal("foreign installation")
	}
	if l.pin(authority, dnatAnchor{Scope: authority}) == nil {
		t.Fatal("empty intent")
	}
	if err = l.pin(authority, anchor); err != nil {
		t.Fatal(err)
	}
	if l.pin(authority, anchor) == nil {
		t.Fatal("activation replay")
	}
	if err = l.Close(); err != nil {
		t.Fatal(err)
	}
	l, err = lockDNAT(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if got, err := l.lookup(authority); err != nil || got != anchor.Intent {
		t.Fatal("controller restart")
	}
	refused(wrong)
	wrong = authority
	wrong.Generation = uuid.New()
	refused(wrong)
	wrong = authority
	wrong.Node = uuid.New()
	refused(wrong)
	wrong = authority
	wrong.Namespace++
	refused(wrong)
	wrong = authority
	wrong.Boot = uuid.New()
	refused(wrong)
	wrong = authority
	wrong.Reservations = []ReservationRef{p.Reservation.Ref}
	wrong.Reservations[0].Version++
	refused(wrong)
	if _, err := controllerScope(install, append(rows, rows...)); err == nil {
		t.Fatal("duplicate")
	}
	file := filepath.Join(dir, "anchor")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	corrupt := append([]byte(nil), data...)
	corrupt[len(corrupt)/2] ^= 1
	for _, bad := range [][]byte{nil, data[:len(data)-1], corrupt, append(data, ' ')} {
		if os.WriteFile(file, bad, 0600) != nil {
			t.Fatal("damage")
		}
		refused(authority)
		if l.pin(authority, anchor) == nil {
			t.Fatal("repair without proof")
		}
	}
	if os.WriteFile(file, data, 0600) != nil || os.Chmod(file, 0644) != nil {
		t.Fatal("mode")
	}
	refused(authority)
	if os.Chmod(file, 0600) != nil {
		t.Fatal("chmod")
	}
	alias := filepath.Join(dir, "alias")
	if os.Link(file, alias) != nil {
		t.Fatal("link")
	}
	refused(authority)
	if os.Remove(file) != nil || os.Symlink(alias, file) != nil {
		t.Fatal("symlink")
	}
	refused(authority)
}

// A valid hash of B's valid journal must not let A withdraw B.
func TestDNATControllerRejectsCrossedJournal(t *testing.T) {
	ns, err := currentNetworkNamespace()
	if err != nil {
		t.Fatal(err)
	}
	agent, controller := t.TempDir(), t.TempDir()
	for _, d := range []string{agent, controller} {
		if err = os.Chmod(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	install := uuid.New()
	p := preparePortFixture(ns, now)
	state := dnatState{Identity: dnatIdentity{Table: 50, Gate: 30, Rules: [32]byte{9}}}
	b, err := newDNATIntent(p, uuid.New(), state, now)
	if err != nil {
		t.Fatal(err)
	}
	disk, err := lockDNAT(agent)
	if err != nil {
		t.Fatal(err)
	}
	scopeB, err := controllerScope(install, []dnatIntent{b})
	if err != nil {
		t.Fatal(err)
	}
	digest, err := disk.save(scopeB, []dnatIntent{b})
	if err != nil || disk.Close() != nil {
		t.Fatal("save B")
	}
	a := b
	a.Proof.Reservation.Ref.ID = uuid.New()
	authority, err := controllerScope(install, []dnatIntent{a})
	if err != nil {
		t.Fatal(err)
	}
	store, err := lockDNAT(controller)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.pin(authority, dnatAnchor{Scope: authority, Intent: digest}); err != nil {
		t.Fatal(err)
	}
	expected, err := store.lookup(authority)
	if err != nil || store.Close() != nil {
		t.Fatal("read A")
	}
	touched := false
	err = recoverDNAT(t.Context(), agent, dnatAnchor{Scope: authority, Intent: expected}, func(context.Context, ExitObservation, uuid.UUID) (dnatState, error) {
		touched = true
		return state, nil
	}, func(context.Context) (uint32, error) { return 1, nil }, func(context.Context, uint32, dnatChange) error { touched = true; return nil })
	if err == nil || touched {
		t.Fatal("foreign intent reached kernel")
	}
}
