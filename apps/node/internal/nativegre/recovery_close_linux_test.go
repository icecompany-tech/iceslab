package nativegre

import (
	"context"
	"errors"
	"testing"
)

func TestRecoveredExecutorCloseKeepsUnconfirmedFenceError(t *testing.T) {
	for _, name := range []string{"entry", "exit"} {
		t.Run(name, func(t *testing.T) {
			f, id, local, kernel := journalFixture()
			if name == "entry" {
				id.NodeID, id.Namespace = f.entry.Claims.NodeID, f.entry.Namespace
				local = Endpoint{NodeID: id.NodeID, Namespace: id.Namespace, Generation: f.entry.Generation}
				kernel.identity, kernel.observed = id, f.entry
			}
			ctx := t.Context()
			path := initializeTestJournal(t, id)
			runtime, err := OpenRecoveredExecutor(ctx, local, kernel, kernel, path, id)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = runtime.Close(context.Background()) })

			kernel.permit = f.plan.ValidUntil
			kernel.fenceErr = errFixtureFailure
			if err := runtime.Close(ctx); !errors.Is(err, errFixtureFailure) || !kernel.allows() {
				t.Fatalf("expected an unconfirmed close with a live permit: %v", err)
			}
			owner := Slot{NodeID: local.NodeID, Namespace: local.Namespace, LinkID: f.plan.LinkID}
			if unlock, err := runtime.journal.Lock(ctx, owner); !errors.Is(err, ErrJournalUnavailable) {
				if unlock != nil {
					unlock()
				}
				t.Fatalf("stopped runtime accepted a journal operation: %v", err)
			}

			// The old runtime no longer owns the directory. Clearing the
			// injected error must neither trigger a write nor acknowledge it.
			kernel.fenceErr = nil
			calls := len(kernel.events)
			if err := runtime.Close(ctx); !errors.Is(err, errFixtureFailure) ||
				len(kernel.events) != calls || !kernel.allows() {
				t.Fatalf("retry acknowledged or altered an unclosed fence: %v", err)
			}

			local.Generation = testID(84)
			restarted, err := OpenRecoveredExecutor(ctx, local, kernel, kernel, path, id)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = restarted.Close(context.Background()) })
			if kernel.allows() || !kernel.foreignPermit {
				t.Fatal("restart failed to close only the installation's permit")
			}
			if err := restarted.Close(ctx); err != nil {
				t.Fatal(err)
			}
			calls = len(kernel.events)
			if err := restarted.Close(ctx); err != nil || len(kernel.events) != calls {
				t.Fatalf("confirmed close was not idempotent: %v", err)
			}
		})
	}
}
