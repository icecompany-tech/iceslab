package exitrights

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestIP03BatchedRecovery(t *testing.T) {
	for _, mode := range []string{"complete", "cancel", "deny", "concurrent", "unavailable"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a, candidates, requests := seededSharedPool(t, 300)
				failed := candidates[0]
				if err := a.SetSharedHealth(failed.ID, failed.PublicIP, false); err != nil {
					t.Fatal(err)
				}
				plan, err := a.PreviewSharedRecovery(failed.ID, requests)
				if err != nil || len(plan.Moves()) != 75 {
					t.Fatal("expected 75 reviewed moves")
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var starts []time.Time
				readFailure := errors.New("permissions unavailable")
				refresh := func(context.Context) ([]Request, error) {
					starts = append(starts, time.Now())
					if len(starts) == 2 {
						switch mode {
						case "cancel":
							cancel()
						case "deny":
							target := plan.Moves()[30].Before
							for i := range requests {
								if requests[i].UserID == target.UserID {
									requests[i].ACL.DeniedProducts = map[string]bool{target.Product: true}
								}
							}
						case "concurrent":
							if err := a.SetSharedHealth(failed.ID, failed.PublicIP, true); err != nil {
								t.Fatal(err)
							}
						case "unavailable":
							return nil, readFailure
						}
					}
					return requests, nil
				}
				expected := a.Assignments()
				n, err := a.RunSharedRecovery(ctx, plan, 25, time.Second, refresh)
				wantErr := map[string]error{"cancel": context.Canceled, "deny": ErrNoAccess, "concurrent": ErrConflict, "unavailable": readFailure}[mode]
				want := 25
				if mode == "complete" {
					want = 75
				}
				if n != want || !errors.Is(err, wantErr) || a.Load(failed.ID) != 75-want {
					t.Fatalf("moved %d, expected %d, error %v", n, want, err)
				}
				if len(starts) != min(want/25+1, 3) {
					t.Fatal("unexpected number of reviews")
				}
				for i := 1; i < len(starts); i++ {
					if starts[i].Sub(starts[i-1]) < time.Second {
						t.Fatal("batch rate exceeded")
					}
				}
				for _, move := range plan.Moves()[:want] {
					for i := range expected {
						if expected[i] == move.Before {
							expected[i] = move.After
						}
					}
				}
				if !slices.Equal(a.Assignments(), expected) {
					t.Fatal("moved an unapproved slot")
				}
				if err := a.ApplySharedRecovery(plan, requests); !errors.Is(err, ErrConflict) {
					t.Fatal("original approval replayed")
				}
			})
		})
	}
}

func TestIP03CancelWhileWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, cs, rs := seededSharedPool(t, 40)
		if err := a.SetSharedHealth(cs[0].ID, cs[0].PublicIP, false); err != nil {
			t.Fatal(err)
		}
		plan, err := a.PreviewSharedRecovery(cs[0].ID, rs)
		if err != nil {
			t.Fatal(err)
		}
		lookup := func(context.Context) ([]Request, error) { return rs, nil }
		if _, err := a.RunSharedRecovery(t.Context(), plan, 0, time.Second, lookup); !errors.Is(err, ErrInvalidRequest) {
			t.Fatal("zero batch allowed")
		}
		if _, err := a.RunSharedRecovery(t.Context(), plan, 5, 0, lookup); !errors.Is(err, ErrInvalidRequest) {
			t.Fatal("unlimited rate allowed")
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		n, err := a.RunSharedRecovery(ctx, plan, 3, time.Hour, lookup)
		if n != 3 || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("timeout moved %d: %v", n, err)
		}
		rest, err := a.PreviewSharedRecovery(cs[0].ID, rs)
		if err != nil || !slices.Equal(rest.Moves(), plan.Moves()[3:]) {
			t.Fatal("resume drift")
		}
		if err := a.ApplySharedRecovery(rest, rs); !errors.Is(err, ErrConflict) {
			t.Fatal("one-shot approval bypassed cooldown")
		}
		early, stop := context.WithTimeout(t.Context(), time.Second)
		defer stop()
		n, err = a.RunSharedRecovery(early, rest, 3, time.Millisecond, lookup)
		if n != 0 || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("fresh approval bypassed cooldown")
		}
		start := time.Now()
		n, err = a.RunSharedRecovery(t.Context(), rest, 3, time.Second, lookup)
		if n != len(rest.Moves()) || err != nil || time.Since(start) != time.Hour {
			t.Fatalf("wrong resumed schedule: %d moves in %s, %v", n, time.Since(start), err)
		}
	})
}
