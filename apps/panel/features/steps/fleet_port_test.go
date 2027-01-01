package steps

import (
	"errors"
	"strings"
	"testing"
)

func TestPortPoolRetriesOSCollisionAndBounds(t *testing.T) {
	calls := 0
	source := []int{41001, 41001, 41002}
	pool := newPortPoolWithSource(func() (int, error) {
		port := source[calls]
		calls++
		return port, nil
	})
	for _, want := range []int{41001, 41002} {
		got, err := pool.reserve()
		if err != nil || got != want {
			t.Fatalf("reserve() = %d, %v; want %d", got, err, want)
		}
	}
	if calls != len(source) {
		t.Fatalf("collision source calls = %d, want %d", calls, len(source))
	}

	exhausted := make([]int, 1+portSelectionAttempts)
	for i := range exhausted {
		exhausted[i] = 41003
	}
	calls = 0
	pool = newPortPoolWithSource(func() (int, error) {
		if calls >= len(exhausted) {
			return 0, errors.New("deterministic source exhausted")
		}
		port := exhausted[calls]
		calls++
		return port, nil
	})
	if got, err := pool.reserve(); err != nil || got != 41003 {
		t.Fatalf("initial reserve() = %d, %v; want 41003", got, err)
	}
	if _, err := pool.reserve(); err == nil || !strings.Contains(err.Error(), "already reserved") {
		t.Fatalf("exhausted reserve() error = %v, want explicit duplicate exhaustion", err)
	}
	if calls != 1+portSelectionAttempts {
		t.Fatalf("exhaustion source calls = %d, want %d", calls, 1+portSelectionAttempts)
	}
}
