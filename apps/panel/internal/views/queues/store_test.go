package queues

import (
	"strings"
	"testing"
)

func TestQueueSpecsExposeAllRiverQueues(t *testing.T) {
	t.Parallel()
	cron, ok := findSpec("cron-tasks")
	if !ok || len(cron.rivers) != 3 {
		t.Fatalf("cron-tasks queues = %#v", cron.rivers)
	}
	if _, ok := findSpec("unknown"); ok {
		t.Fatal("unknown queue unexpectedly accepted")
	}
}

func TestStatesFor(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"failed", "waiting", "active", "delayed", "completed"} {
		if states, ok := statesFor(name); !ok || len(states) == 0 {
			t.Fatalf("state %q was not mapped", name)
		}
	}
	if _, ok := statesFor("all"); ok {
		t.Fatal("all must be rejected by the operator contract")
	}
}

func TestRefForIsStableAndOpaque(t *testing.T) {
	t.Parallel()
	ref := refFor("cron-tasks", 42)
	if len(ref) != 64 || strings.Trim(ref, "0123456789abcdef") != "" {
		t.Fatalf("ref = %q", ref)
	}
	if ref != refFor("cron-tasks", 42) || ref == refFor("cron-tasks", 43) {
		t.Fatal("ref is not deterministic and unique")
	}
}
